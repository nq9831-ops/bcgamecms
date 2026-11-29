package recon

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	ErrSourceNotConfigured = errors.New("recon: statement source not configured")
	ErrInvalidSource       = errors.New("recon: invalid statement source")
	ErrInvalidStatement    = errors.New("recon: invalid statement content")
)

// RunRequest filters configured sources. It never accepts arbitrary URLs.
type RunRequest struct {
	SourceName string `json:"source"`
	TenantID   string `json:"tenant_id"`
	ChannelID  string `json:"channel_id"`
	Kind       string `json:"kind"`
	BizDate    string `json:"biz_date"`
}

type SourceRunResult struct {
	SourceName string `json:"source"`
	Kind       string `json:"kind"`
	BatchID    string `json:"batch_id,omitempty"`
	ETag       string `json:"etag,omitempty"`
	Skipped    bool   `json:"skipped"`
	ErrorCode  string `json:"error_code,omitempty"`
}

type RunReport struct {
	Results  []SourceRunResult `json:"results"`
	Imported int               `json:"imported"`
	Skipped  int               `json:"skipped"`
	Failed   int               `json:"failed"`
}

// StatementRunner coordinates fetch, validation and atomic import. ETags are
// remembered only after a successful import and kept in memory, never logged.
type StatementRunner struct {
	store   *Store
	fetcher StatementFetcher
	sources []Source
	now     func() time.Time
	mu      sync.Mutex
	etags   map[string]string
}

// ValidateSources validates deployment configuration without opening a store or
// network connection. Source names must be unique so ETags cannot cross wires.
func ValidateSources(sources []Source) error {
	seen := make(map[string]struct{})
	for i := range sources {
		source := &sources[i]
		source.Name = strings.TrimSpace(source.Name)
		source.TenantID = strings.TrimSpace(source.TenantID)
		source.ChannelID = strings.TrimSpace(source.ChannelID)
		source.Kind = strings.ToLower(strings.TrimSpace(source.Kind))
		source.Format = strings.ToLower(strings.TrimSpace(source.Format))
		parsed, err := url.Parse(source.URL)
		if source.Name == "" || source.TenantID == "" || source.ChannelID == "" || source.Kind != "deposit" && source.Kind != "withdrawal" ||
			source.Format != "csv" && source.Format != "json" || err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.User != nil {
			return fmt.Errorf("%w: source %q", ErrInvalidSource, source.Name)
		}
		if _, exists := seen[source.Name]; exists {
			return fmt.Errorf("%w: duplicate source name %q", ErrInvalidSource, source.Name)
		}
		seen[source.Name] = struct{}{}
	}
	return nil
}

func NewStatementRunner(store *Store, fetcher StatementFetcher, sources []Source, now func() time.Time) (*StatementRunner, error) {
	if store == nil || fetcher == nil {
		return nil, fmt.Errorf("%w: store and fetcher are required", ErrInvalidSource)
	}
	if err := ValidateSources(sources); err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	return &StatementRunner{store: store, fetcher: fetcher, sources: sources, now: now, etags: make(map[string]string)}, nil
}

func (r *StatementRunner) Run(ctx context.Context, request RunRequest) (RunReport, error) {
	report := RunReport{Results: make([]SourceRunResult, 0)}
	sources, err := r.selectSources(request)
	if err != nil {
		return report, err
	}
	bizDate := request.BizDate
	if bizDate == "" {
		bizDate = r.now().UTC().Format(time.DateOnly)
	}
	if _, err := time.Parse(time.DateOnly, bizDate); err != nil {
		return report, fmt.Errorf("%w: biz_date must be YYYY-MM-DD", ErrInvalidSource)
	}
	var runErrors []error
	for _, configured := range sources {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		source := configured
		if source.BizDate != "" {
			source.BizDate = bizDate
		}
		r.mu.Lock()
		if source.ETag == "" {
			source.ETag = r.etags[source.Name]
		}
		r.mu.Unlock()
		result, err := r.runSource(ctx, source, bizDate)
		report.Results = append(report.Results, result)
		switch {
		case err == nil && result.Skipped:
			report.Skipped++
		case err == nil:
			report.Imported++
		default:
			report.Failed++
			runErrors = append(runErrors, fmt.Errorf("%s: %w", source.Name, err))
		}
	}
	return report, errors.Join(runErrors...)
}

func (r *StatementRunner) runSource(ctx context.Context, source Source, bizDate string) (SourceRunResult, error) {
	result := SourceRunResult{SourceName: source.Name, Kind: source.Kind}
	statement, err := r.fetcher.Fetch(ctx, source)
	if errors.Is(err, ErrNotModified) {
		result.Skipped = true
		result.ETag = source.ETag
		return result, nil
	}
	if err != nil {
		result.ErrorCode = statementErrorCode(err)
		return result, err
	}
	data := statement.Body
	if statement.Format == "json" {
		data, err = normalizeJSONStatement(data, source.Kind)
		if err != nil {
			result.ErrorCode = "INVALID_STATEMENT"
			return result, err
		}
	} else if statement.Format != "csv" {
		result.ErrorCode = "INVALID_STATEMENT"
		return result, fmt.Errorf("%w: unsupported format", ErrInvalidStatement)
	}
	input := ImportInput{TenantID: source.TenantID, ChannelID: source.ChannelID, BizDate: bizDate, FileName: source.Name + ".csv", CSV: data}
	var batchID string
	if source.Kind == "withdrawal" {
		batchID, err = r.store.ImportWithdrawalCSV(ctx, input)
	} else {
		batchID, err = r.store.ImportCSV(ctx, input)
	}
	if err != nil {
		result.ErrorCode = "IMPORT_FAILED"
		return result, err
	}
	result.BatchID, result.ETag = batchID, statement.ETag
	r.mu.Lock()
	if statement.ETag != "" {
		r.etags[source.Name] = statement.ETag
	}
	r.mu.Unlock()
	return result, nil
}

func (r *StatementRunner) selectSources(request RunRequest) ([]Source, error) {
	kind := strings.ToLower(strings.TrimSpace(request.Kind))
	if kind != "" && kind != "deposit" && kind != "withdrawal" {
		return nil, fmt.Errorf("%w: unsupported kind", ErrInvalidSource)
	}
	selected := make([]Source, 0)
	for _, source := range r.sources {
		if request.SourceName != "" && source.Name != request.SourceName ||
			request.TenantID != "" && source.TenantID != request.TenantID ||
			request.ChannelID != "" && source.ChannelID != request.ChannelID ||
			kind != "" && source.Kind != kind {
			continue
		}
		selected = append(selected, source)
	}
	if len(selected) == 0 {
		return nil, ErrSourceNotConfigured
	}
	return selected, nil
}

func statementErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrStatementTooLarge):
		return "STATEMENT_TOO_LARGE"
	case errors.Is(err, ErrStatementRejected):
		return "SOURCE_REJECTED"
	case errors.Is(err, context.DeadlineExceeded):
		return "SOURCE_TIMEOUT"
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	default:
		return "FETCH_FAILED"
	}
}

func normalizeJSONStatement(data []byte, kind string) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var payload any
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("%w: decode JSON: %v", ErrInvalidStatement, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing JSON value", ErrInvalidStatement)
	}
	if object, ok := payload.(map[string]any); ok {
		payload = object["rows"]
	}
	rows, ok := payload.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: expected an array or object with rows", ErrInvalidStatement)
	}
	var output bytes.Buffer
	writer := csv.NewWriter(&output)
	columns := withdrawalCSVColumns
	if kind == "deposit" {
		columns = csvColumns
	}
	if err := writer.Write(columns); err != nil {
		return nil, err
	}
	for _, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: row must be an object", ErrInvalidStatement)
		}
		record := make([]string, len(columns))
		for i, column := range columns {
			key := column
			if kind == "withdrawal" && column == "amount" {
				key = "amount"
			}
			text, exists, err := jsonField(row, key)
			if err != nil || !exists && column != "merchant_order_id" && column != "order_id" {
				return nil, fmt.Errorf("%w: invalid %s", ErrInvalidStatement, column)
			}
			record[i] = text
		}
		if err := writer.Write(record); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func jsonField(row map[string]any, key string) (string, bool, error) {
	value, exists := row[key]
	if !exists || value == nil {
		return "", exists, nil
	}
	switch typed := value.(type) {
	case string:
		return typed, true, nil
	case json.Number:
		if _, err := typed.Int64(); err != nil {
			return "", true, err
		}
		return typed.String(), true, nil
	default:
		return "", true, fmt.Errorf("not a string or integer")
	}
}
