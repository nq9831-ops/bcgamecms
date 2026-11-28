package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestSchedulerIntegrityAndFanoutJobsUseConfiguredSchemas(t *testing.T) {
	const databaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	ctx := context.Background()
	admin, err := newSchedulerPool(databaseURL, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	schemas := Schemas{
		Deposit: "sched_deposit", Withdraw: "sched_withdraw", Game: "sched_game",
		Notify: "sched_notify", Recon: "sched_recon", Ledger: "sched_ledger",
	}
	allSchemas := []string{
		schemas.Ledger, schemas.Deposit, schemas.Withdraw,
		schemas.Game, schemas.Notify, schemas.Recon,
	}
	for _, schema := range allSchemas {
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
			t.Fatalf("reset %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range allSchemas {
			if _, err := admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
				t.Errorf("cleanup %s: %v", schema, err)
			}
		}
	})

	migrations := map[string][]string{
		schemas.Ledger:   {"001_init.sql", "002_platform_subjects.sql"},
		schemas.Deposit:  {"001_init.sql", "002_diffs.sql"},
		schemas.Withdraw: {"001_init.sql", "002_payout.sql", "003_payee_display.sql"},
		schemas.Game:     {"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql"},
		schemas.Notify:   {"001_init.sql", "002_dispatch_lease.sql", "003_fanout_dedupe.sql"},
		schemas.Recon:    {"001_init.sql", "002_integrity.sql"},
	}
	for schema, files := range migrations {
		pool, err := newSchedulerPool(databaseURL, schema)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			sql, err := os.ReadFile("../../db/" + map[string]string{
				schemas.Ledger: "ledger", schemas.Deposit: "deposit", schemas.Withdraw: "withdraw",
				schemas.Game: "game", schemas.Notify: "notify", schemas.Recon: "recon",
			}[schema] + "/migrations/" + file)
			if err != nil {
				pool.Close()
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				pool.Close()
				t.Fatalf("apply %s/%s: %v", schema, file, err)
			}
		}
		pool.Close()
	}

	jobs, closePools, err := newJobs(ctx, Config{
		Version: 1, DatabaseURL: databaseURL, Schemas: schemas, Tenants: []string{"t1"},
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			NotifyDispatch: time.Minute, NotifyFanout: time.Minute, Integrity: time.Hour,
		},
	}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closePools()

	depositPool, err := newSchedulerPool(databaseURL, schemas.Deposit)
	if err != nil {
		t.Fatal(err)
	}
	defer depositPool.Close()
	notifyPool, err := newSchedulerPool(databaseURL, schemas.Notify)
	if err != nil {
		t.Fatal(err)
	}
	defer notifyPool.Close()
	at := time.Now().UTC()
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('sched-channel', 't1', 'card', 'bank', 'CNY', 1, 1000000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, credited_at, created_at)
		VALUES ('sched-deposit', 't1', 'sched-user', 'sched-channel', 123, 'CNY', 4,
			'sched-key', $1, $1, $1)`, at); err != nil {
		t.Fatal(err)
	}

	byName := make(map[string]Job, len(jobs))
	for _, job := range jobs {
		byName[job.Name()] = job
	}
	for _, name := range []string{"depositRetry", "settlementSweep", "notifyDispatch", "notifyFanout", "integrity"} {
		if byName[name] == nil {
			t.Fatalf("missing job %s", name)
		}
	}
	if err := byName["integrity"].Run(ctx); err != nil {
		t.Fatalf("integrity job: %v", err)
	}
	var findings int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM sched_recon.recon_integrity_findings WHERE tenant_id='t1' AND kind='deposit_missing_journal'").Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if findings != 1 {
		t.Fatalf("integrity findings=%d, want 1", findings)
	}
	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout job: %v", err)
	}
	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout replay: %v", err)
	}
	var messages int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM sched_notify.inapp_messages WHERE tenant_id='t1' AND event_id='deposit:sched-deposit:credited'").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 1 {
		t.Fatalf("fanout messages=%d, want 1", messages)
	}
}
