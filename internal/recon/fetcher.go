package recon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultStatementMaxBytes int64 = 1 << 20

var (
	// ErrNotModified means the source's ETag still matches; no import is needed.
	ErrNotModified = errors.New("recon: statement not modified")
	// ErrStatementRejected identifies a non-success upstream HTTP status.
	ErrStatementRejected = errors.New("recon: statement source rejected request")
	// ErrStatementTooLarge identifies a response beyond the configured byte limit.
	ErrStatementTooLarge = errors.New("recon: statement exceeds size limit")
)

// Source is deployment-configured statement identity. Headers may contain
// credentials and must never be logged or returned in errors.
type Source struct {
	Name      string            `json:"name"`
	URL       string            `json:"url"`
	TenantID  string            `json:"tenant_id"`
	ChannelID string            `json:"channel_id"`
	Kind      string            `json:"kind"`
	BizDate   string            `json:"biz_date,omitempty"`
	Format    string            `json:"format"`
	ETag      string            `json:"etag,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// Statement is an immutable source response. Body has already passed the size
// limit and retains its original CSV or JSON representation for validation.
type Statement struct {
	Body   []byte
	Format string
	ETag   string
}

// StatementFetcher abstracts HTTP today and SFTP when a dependency is approved.
type StatementFetcher interface {
	Fetch(context.Context, Source) (Statement, error)
}

// HTTPStatementFetcher retrieves statements with bounded time and response size.
type HTTPStatementFetcher struct {
	Client   *http.Client
	Timeout  time.Duration
	MaxBytes int64
}

func NewHTTPStatementFetcher(timeout time.Duration) *HTTPStatementFetcher {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &HTTPStatementFetcher{
		Client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Timeout: timeout, MaxBytes: defaultStatementMaxBytes,
	}
}

func (f *HTTPStatementFetcher) Fetch(ctx context.Context, source Source) (Statement, error) {
	parsedURL, err := url.Parse(source.URL)
	if err != nil || parsedURL.Host == "" || parsedURL.Scheme != "http" && parsedURL.Scheme != "https" || parsedURL.User != nil {
		return Statement{}, fmt.Errorf("recon: invalid statement source URL")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return Statement{}, fmt.Errorf("recon: create statement request: %w", err)
	}
	for key, value := range source.Headers {
		request.Header.Set(key, value)
	}
	if source.ETag != "" {
		request.Header.Set("If-None-Match", source.ETag)
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	client := f.Client
	if client == nil {
		client = NewHTTPStatementFetcher(timeout).Client
	}
	response, err := client.Do(request)
	if err != nil {
		return Statement{}, fmt.Errorf("recon: fetch statement: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		return Statement{}, ErrNotModified
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Statement{}, fmt.Errorf("%w: HTTP status %d", ErrStatementRejected, response.StatusCode)
	}
	limit := f.MaxBytes
	if limit <= 0 {
		limit = defaultStatementMaxBytes
	}
	if response.ContentLength > limit {
		return Statement{}, ErrStatementTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return Statement{}, fmt.Errorf("recon: read statement: %w", err)
	}
	if int64(len(body)) > limit {
		return Statement{}, ErrStatementTooLarge
	}
	format := strings.ToLower(strings.TrimSpace(source.Format))
	if format == "" {
		format = statementFormat(response.Header.Get("Content-Type"))
	}
	if format != "csv" && format != "json" {
		return Statement{}, fmt.Errorf("recon: statement format must be csv or json")
	}
	return Statement{Body: body, Format: format, ETag: response.Header.Get("ETag")}, nil
}

func statementFormat(contentType string) string {
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch mediaType {
	case "text/csv", "application/csv":
		return "csv"
	case "application/json", "text/json":
		return "json"
	default:
		return ""
	}
}
