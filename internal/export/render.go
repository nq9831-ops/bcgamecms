package export

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"
)

// Row is one exported record keyed by column name.
type Row map[string]any

// DataSource supplies the rows a job's scope selects. The limit is the
// configured MaxRows; implementations must not return more.
type DataSource interface {
	Rows(ctx context.Context, tenantID, objectType string, query json.RawMessage, limit int) ([]Row, error)
}

// Masker redacts sensitive field values before they reach the file.
type Masker interface {
	Mask(field string, value any) any
}

// FileStore persists the rendered file and reopens it for download.
type FileStore interface {
	Save(ctx context.Context, tenantID, namespace, kind string, data []byte, mime string) (string, error)
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

func (s *Store) SetDataSource(ds DataSource) { s.source = ds }
func (s *Store) SetMasker(m Masker)          { s.masker = m }
func (s *Store) SetFileStore(fs FileStore)   { s.files = fs }

// Render turns an approved job into a masked, watermarked CSV and marks it
// ready. Only JobApproved jobs (or a JobRendering retry) may render; anything
// else answers EXP_NOT_APPROVED with 409. Returns the number of rows written.
func (s *Store) Render(ctx context.Context, tenantID, jobID string) (int, error) {
	job, err := s.Get(ctx, tenantID, jobID)
	if err != nil {
		return 0, err
	}
	if job.Status != JobApproved && job.Status != JobRendering {
		return 0, &Violation{Code: "EXP_NOT_APPROVED", HTTPStatus: 409}
	}
	if s.source == nil || s.files == nil {
		return 0, fmt.Errorf("export: data source or file store not configured")
	}
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1 WHERE id=$2 AND status=$3`, s.tables.jobs),
		JobRendering, jobID, JobApproved); err != nil {
		return 0, err
	}
	rows, err := s.source.Rows(ctx, tenantID, job.ObjectType, job.Query, s.cfg.MaxRows)
	if err != nil {
		return 0, err
	}
	if len(rows) > s.cfg.MaxRows {
		return 0, &Violation{Code: "EXP_SCOPE_TOO_LARGE", HTTPStatus: 422}
	}
	body, err := s.encodeCSV(job, rows)
	if err != nil {
		return 0, err
	}
	key, err := s.files.Save(ctx, tenantID, "export", jobID+".csv", body, "text/csv")
	if err != nil {
		return 0, err
	}
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1, file_id=$2, row_count=$3 WHERE id=$4`, s.tables.jobs),
		JobReady, key, len(rows), jobID); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// csvCell neutralises spreadsheet formula injection. Go's csv.Writer only
// quotes on delimiter/quote/newline, so a stored value such as a nickname
// `=HYPERLINK(...)` or `@cmd|...` would be evaluated when an operator opens the
// export in Excel or Sheets. Since export's contract is 受控导出, any cell whose
// first byte is a formula trigger gets a leading single quote, which spreadsheet
// apps treat as literal text. Triggers are ASCII, so the byte test cannot split
// a multi-byte rune. Side effect: a negative number exports as text.
func csvCell(value string) string {
	if value == "" {
		return value
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	}
	return value
}

// encodeCSV prefixes the file with a watermark comment line and appends a
// per-row _watermark column carrying the requesting actor, UTC timestamp and
// declared purpose, so any leaked CSV is attributable. Every emitted value
// goes through csvCell, so a stored formula cannot execute in a spreadsheet.
func (s *Store) encodeCSV(job Job, rows []Row) ([]byte, error) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# export by %s at %s purpose %s\n", job.RequestedBy, time.Now().UTC().Format(time.RFC3339), job.Purpose)
	if len(rows) == 0 {
		return buf.Bytes(), nil
	}
	columns := make([]string, 0, len(rows[0]))
	for key := range rows[0] {
		columns = append(columns, key)
	}
	sort.Strings(columns)
	writer := csv.NewWriter(&buf)
	header := append(append([]string{}, columns...), "_watermark")
	if err := writer.Write(header); err != nil {
		return nil, err
	}
	watermark := job.RequestedBy + "|" + time.Now().UTC().Format(time.RFC3339) + "|" + job.Purpose
	for _, row := range rows {
		record := make([]string, 0, len(header))
		for _, column := range columns {
			value := row[column]
			if s.masker != nil {
				value = s.masker.Mask(column, value)
			}
			record = append(record, csvCell(fmt.Sprint(value)))
		}
		record = append(record, csvCell(watermark))
		if err := writer.Write(record); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
