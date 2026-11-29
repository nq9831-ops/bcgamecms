package recon

import (
	"context"
	"errors"
	"testing"
	"time"
)

type scriptedFetcher struct {
	statement Statement
	err       error
	calls     int
	source    Source
}

func (f *scriptedFetcher) Fetch(_ context.Context, source Source) (Statement, error) {
	f.calls++
	f.source = source
	return f.statement, f.err
}

func TestStatementRunnerImportsAndSkipsWithoutDirtyWrites(t *testing.T) {
	f := setupWithdrawalRecon(t)
	valid := makeWithdrawalCSV(t, withdrawalCSVRow{ChannelOrderID: "channel-only", Amount: 500})
	fetcher := &scriptedFetcher{statement: Statement{Body: valid, Format: "csv", ETag: `"next"`}}
	runner, err := NewStatementRunner(f.store, fetcher, []Source{{
		Name: "withdrawals", URL: "https://channel.invalid/w", TenantID: "t1", ChannelID: "bank_cn_01", Kind: "withdrawal", Format: "csv",
	}}, func() time.Time { return time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), RunRequest{})
	if err != nil || report.Imported != 1 || len(report.Results) != 1 || report.Results[0].BatchID == "" || report.Results[0].ETag != `"next"` {
		t.Fatalf("run = %+v, %v", report, err)
	}
	assertReconCounts(t, f, 1, 1, 0)

	fetcher.err = ErrNotModified
	report, err = runner.Run(context.Background(), RunRequest{})
	if err != nil || report.Skipped != 1 || report.Imported != 0 {
		t.Fatalf("304 run = %+v, %v", report, err)
	}
	if fetcher.source.ETag != `"next"` {
		t.Fatalf("conditional ETag = %q", fetcher.source.ETag)
	}
	assertReconCounts(t, f, 1, 1, 0)

	for _, tc := range []struct {
		name string
		err  error
		body []byte
	}{
		{name: "upstream failure", err: ErrStatementRejected},
		{name: "malformed statement", body: []byte("not,a,statement\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badFetcher := &scriptedFetcher{err: tc.err, statement: Statement{Body: tc.body, Format: "csv"}}
			badRunner, err := NewStatementRunner(f.store, badFetcher, []Source{{Name: "bad", URL: "https://channel.invalid/bad", TenantID: "t1", ChannelID: "bank_cn_01", Kind: "withdrawal", Format: "csv"}}, func() time.Time { return time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC) })
			if err != nil {
				t.Fatal(err)
			}
			report, err := badRunner.Run(context.Background(), RunRequest{})
			if err == nil || report.Failed != 1 || report.Imported != 0 || report.Results[0].ErrorCode == "" {
				t.Fatalf("failed run = %+v, %v", report, err)
			}
			assertReconCounts(t, f, 1, 1, 0)
		})
	}
}

func TestStatementRunnerNormalizesJSONAndFiltersConfiguredSources(t *testing.T) {
	f := setupRecon(t)
	fetcher := &scriptedFetcher{statement: Statement{Format: "json", Body: []byte(`{"rows":[{"channel_order_id":"json-channel","merchant_order_id":"","amount_minor":125,"currency":"CNY","status":"SUCCESS","occurred_at":"2026-01-10T00:00:00Z","direction":"in"}]}`)}}
	runner, err := NewStatementRunner(f.store, fetcher, []Source{
		{Name: "deposit", URL: "https://channel.invalid/d", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "json"},
		{Name: "other", URL: "https://channel.invalid/o", TenantID: "t2", ChannelID: "ch2", Kind: "deposit", Format: "csv"},
	}, func() time.Time { return time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	report, err := runner.Run(context.Background(), RunRequest{TenantID: "t1"})
	if err != nil || report.Imported != 1 || fetcher.calls != 1 || fetcher.source.Name != "deposit" {
		t.Fatalf("JSON run = %+v, %v calls=%d source=%+v", report, err, fetcher.calls, fetcher.source)
	}
	entries, err := f.store.ListEntries(context.Background(), "t1", EntryFilter{})
	if err != nil || len(entries) != 1 || entries[0].ChannelAmountMinor == nil || *entries[0].ChannelAmountMinor != 125 {
		t.Fatalf("JSON entries = %+v, %v", entries, err)
	}
	if _, err := runner.Run(context.Background(), RunRequest{TenantID: "t2", ChannelID: "ch1"}); err == nil {
		t.Fatal("unconfigured source selection must fail")
	}
}

func TestStatementRunnerRejectsInvalidSources(t *testing.T) {
	f := setupRecon(t)
	for _, sources := range [][]Source{
		{{Name: "missing-url", TenantID: "t1", ChannelID: "ch1", Kind: "deposit"}},
		{{Name: "bad-kind", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "other"}},
		{{Name: "duplicate", URL: "https://channel.invalid/a", TenantID: "t1", ChannelID: "ch1", Kind: "deposit"}, {Name: "duplicate", URL: "https://channel.invalid/b", TenantID: "t1", ChannelID: "ch1", Kind: "deposit"}},
	} {
		if _, err := NewStatementRunner(f.store, &scriptedFetcher{}, sources, nil); err == nil {
			t.Fatalf("invalid sources accepted: %+v", sources)
		}
	}
}

func TestStatementRunnerHonorsContextCancellation(t *testing.T) {
	f := setupRecon(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fetcher := &scriptedFetcher{err: context.Canceled}
	runner, err := NewStatementRunner(f.store, fetcher, []Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, func() time.Time { return time.Now() })
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.Run(ctx, RunRequest{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want canceled", err)
	}
}
