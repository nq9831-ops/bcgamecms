package export

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

type fakeSource struct{ rows []Row }

func (f *fakeSource) Rows(context.Context, string, string, json.RawMessage, int) ([]Row, error) {
	return f.rows, nil
}

type memoryFiles struct{ data map[string][]byte }

func newMemoryFiles() *memoryFiles { return &memoryFiles{data: map[string][]byte{}} }

func (m *memoryFiles) Save(_ context.Context, tenantID, namespace, kind string, data []byte, _ string) (string, error) {
	key := tenantID + "/" + namespace + "/" + kind
	m.data[key] = append([]byte(nil), data...)
	return key, nil
}

func (m *memoryFiles) Open(_ context.Context, key string) (io.ReadCloser, error) {
	body, ok := m.data[key]
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(strings.NewReader(string(body))), nil
}

type phoneMasker struct{}

func (phoneMasker) Mask(field string, value any) any {
	if field != "phone" {
		return value
	}
	text, ok := value.(string)
	if !ok || len(text) < 4 {
		return "***"
	}
	return "***" + text[len(text)-4:]
}

func approveJob(t *testing.T, s *Store, jobID string) {
	t.Helper()
	ctx := context.Background()
	var approvalID string
	if err := s.pool.QueryRow(ctx, `SELECT id FROM approvals WHERE object_type='export_job' AND object_id=$1`, jobID).Scan(&approvalID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.approvals.Act(ctx, "t1", approvalID, "dpo", true, "approved"); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "t1", jobID); err != nil {
		t.Fatal(err)
	}
}

func TestRenderRequiresApproval(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "b1"}}})
	s.SetFileStore(newMemoryFiles())
	_, err = s.Render(ctx, "t1", job.ID)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_NOT_APPROVED" {
		t.Fatalf("err=%v want EXP_NOT_APPROVED", err)
	}
}

func TestRenderMasksAndWatermarks(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job, _ := s.Request(ctx, "t1", "ops1", "月度对账", "users", map[string]any{}, 1)
	approveJob(t, s, job.ID)
	files := newMemoryFiles()
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "u1", "phone": "13800001111"}}})
	s.SetFileStore(files)
	s.SetMasker(phoneMasker{})
	n, err := s.Render(ctx, "t1", job.ID)
	if err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v", n, err)
	}
	var key string
	if err := s.pool.QueryRow(ctx, `SELECT file_id FROM export_jobs WHERE id=$1`, job.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	rc, err := files.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	text := string(body)
	if strings.Contains(text, "13800001111") {
		t.Fatalf("phone must be masked: %s", text)
	}
	if !strings.Contains(text, "***1111") {
		t.Fatalf("masked tail missing: %s", text)
	}
	if !strings.Contains(text, "ops1") || !strings.Contains(text, "月度对账") {
		t.Fatalf("watermark must carry actor and purpose: %s", text)
	}
}

// csvRecords parses a rendered export body, dropping the leading watermark
// comment line, into header + data records.
func csvRecords(t *testing.T, body string) [][]string {
	t.Helper()
	_, rest, found := strings.Cut(body, "\n")
	if !found {
		t.Fatalf("body has no watermark line: %q", body)
	}
	reader := csv.NewReader(strings.NewReader(rest))
	records, err := reader.ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v (body=%q)", err, body)
	}
	if len(records) < 2 {
		t.Fatalf("records=%d want header plus data row", len(records))
	}
	return records
}

// TestRenderNeutralizesCSVFormulas: export's promise is 受控导出, so a stored
// value that a spreadsheet would evaluate (nickname `=HYPERLINK(...)`, `+1`,
// `-45`, `@cmd|...`, tab- or CR-leading cells) must reach the file inert.
func TestRenderNeutralizesCSVFormulas(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "月度对账", "users", map[string]any{}, 6)
	if err != nil {
		t.Fatal(err)
	}
	approveJob(t, s, job.ID)
	files := newMemoryFiles()
	hostile := map[string]string{
		"link":  `=HYPERLINK("http://evil.example","x")`,
		"plus":  "+1",
		"minus": "-45",
		"at":    "@cmd|'/c calc'!A0",
		"tab":   "\tprefixed",
		"cr":    "\rprefixed",
	}
	s.SetDataSource(&fakeSource{rows: []Row{
		{"link": hostile["link"], "plus": hostile["plus"], "minus": hostile["minus"],
			"at": hostile["at"], "tab": hostile["tab"], "cr": hostile["cr"], "plain": "ok"},
	}})
	s.SetFileStore(files)
	if _, err := s.Render(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := s.pool.QueryRow(ctx, `SELECT file_id FROM export_jobs WHERE id=$1`, job.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	rc, err := files.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	records := csvRecords(t, string(body))
	header := records[0]
	row := records[1]
	if len(header) != len(row) {
		t.Fatalf("header=%d row=%d fields", len(header), len(row))
	}
	for i, column := range header {
		want, hostileCell := hostile[column]
		if !hostileCell {
			continue
		}
		if !strings.HasPrefix(row[i], "'") {
			t.Fatalf("column %s must be formula-guarded, got %q", column, row[i])
		}
		if strings.TrimPrefix(row[i], "'") != want {
			t.Fatalf("column %s payload changed: %q want %q", column, strings.TrimPrefix(row[i], "'"), want)
		}
	}
	// no emitted cell may start with a formula trigger
	for i, cell := range row {
		switch cell[0] {
		case '=', '+', '-', '@', '\t', '\r':
			t.Fatalf("cell %d (%s) still starts with a formula trigger: %q", i, header[i], cell)
		}
	}
	// a benign value keeps its exact text
	if idx := indexOfColumn(header, "plain"); idx < 0 || row[idx] != "ok" {
		t.Fatalf("benign cell must stay untouched: header=%v row=%v", header, row)
	}
}

func indexOfColumn(header []string, name string) int {
	for i, item := range header {
		if item == name {
			return i
		}
	}
	return -1
}
