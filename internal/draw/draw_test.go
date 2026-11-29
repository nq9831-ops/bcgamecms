package draw

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

const drawTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type drawTestEnv struct {
	pool  *pgxpool.Pool
	store *Store
}

func setupDrawTest(t *testing.T) drawTestEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("w43_draw_%d", os.Getpid())
	base, err := pgxpool.New(ctx, drawTestDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := base.Ping(ctx); err != nil {
		base.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := base.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		base.Close()
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		base.Close()
	})

	migration, err := os.ReadFile("../../db/game/migrations/010_draws.sql")
	if err != nil {
		t.Fatalf("read draw migration: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(drawTestDSN)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect draw schema: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply draw migration: %v", err)
	}
	store, err := NewStore(pool, schema)
	if err != nil {
		t.Fatalf("new draw store: %v", err)
	}
	return drawTestEnv{pool: pool, store: store}
}

func validDrawInput() CreateDrawInput {
	return CreateDrawInput{
		ID:              "draw-1",
		TenantID:        "tenant-1",
		GameID:          "dice",
		TableID:         "table-1",
		PeriodNo:        100,
		RoundNo:         1,
		Result:          "dice=4,5,6",
		BettingOpensAt:  time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		BettingClosesAt: time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC),
		DrawAt:          time.Date(2020, 1, 1, 0, 1, 5, 0, time.UTC),
	}
}

func TestCreateDrawSealsResultAndSafeProjection(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	created, err := env.store.CreateDraw(ctx, validDrawInput())
	if err != nil {
		t.Fatalf("CreateDraw: %v", err)
	}
	if created.Status != StatusUpcoming {
		t.Fatalf("status = %q, want %q", created.Status, StatusUpcoming)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(created.Commitment) {
		t.Fatalf("commitment = %q, want HMAC-SHA256 hex", created.Commitment)
	}

	got, err := env.store.GetDraw(ctx, "tenant-1", "draw-1")
	if err != nil {
		t.Fatalf("GetDraw: %v", err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"result"`, `"reveal"`, `"server_seed"`, `"nonce"`, validDrawInput().Result} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("safe draw projection leaked %q: %s", forbidden, encoded)
		}
	}

	var result, serverSeed, nonce, commitment string
	if err := readSealedResultWithVaultAccess(ctx, env, "draw-1", &result, &serverSeed, &nonce, &commitment); err != nil {
		t.Fatalf("read sealed result: %v", err)
	}
	if result != validDrawInput().Result || serverSeed == "" || nonce == "" || commitment != created.Commitment {
		t.Fatalf("sealed result = (%q, %q, %q, %q)", result, serverSeed, nonce, commitment)
	}
	if !verifyTestCommitment(validDrawInput(), serverSeed, nonce, commitment) {
		t.Fatal("stored commitment is not HMAC-SHA256 over draw identity, nonce, and result")
	}
}

func TestLifecycleRevealAndVoidRules(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Reveal(ctx, "tenant-1", "draw-1"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Reveal before close error = %v, want ErrInvalidTransition", err)
	}
	if _, err := env.store.Commit(ctx, "tenant-1", "draw-1"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := env.store.CloseBetting(ctx, "tenant-1", "draw-1"); err != nil {
		t.Fatalf("CloseBetting: %v", err)
	}
	revealed, err := env.store.Reveal(ctx, "tenant-1", "draw-1")
	if err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if revealed.Status != StatusResultPublished || revealed.Result != validDrawInput().Result || revealed.ServerSeed == "" || revealed.Nonce == "" {
		t.Fatalf("revealed draw = %+v", revealed)
	}
	if !verifyTestCommitment(validDrawInput(), revealed.ServerSeed, revealed.Nonce, revealed.Commitment) {
		t.Fatal("reveal does not match published commitment")
	}

	voided, err := env.store.WithRefunder(noopRefunder{}).Void(ctx, "tenant-1", "draw-1", "operator discovered invalid result payload")
	if err != nil {
		t.Fatalf("Void: %v", err)
	}
	if voided.Status != StatusVoided {
		t.Fatalf("void status = %q", voided.Status)
	}
	if _, err := env.store.Commit(ctx, "tenant-1", "draw-1"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Commit voided draw error = %v, want ErrInvalidTransition", err)
	}

	replacement := validDrawInput()
	replacement.ID = "draw-2"
	replacement.RoundNo = 2
	if _, err := env.store.CreateDraw(ctx, replacement); err != nil {
		t.Fatalf("create replacement draw: %v", err)
	}
}

func TestLifecycleTimeGatesUseDatabaseClock(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	var dbNow time.Time
	if err := env.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}

	t.Run("commit waits for betting open", func(t *testing.T) {
		input := validDrawInput()
		input.ID = "draw-future-open"
		input.RoundNo = 11
		input.BettingOpensAt = dbNow.Add(time.Hour)
		input.BettingClosesAt = dbNow.Add(2 * time.Hour)
		input.DrawAt = dbNow.Add(3 * time.Hour)
		if _, err := env.store.CreateDraw(ctx, input); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Commit(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early Commit error = %v, want ErrInvalidTransition", err)
		}
	})

	t.Run("close waits for betting close", func(t *testing.T) {
		input := validDrawInput()
		input.ID = "draw-future-close"
		input.RoundNo = 12
		input.BettingOpensAt = dbNow.Add(-2 * time.Hour)
		input.BettingClosesAt = dbNow.Add(time.Hour)
		input.DrawAt = dbNow.Add(2 * time.Hour)
		if _, err := env.store.CreateDraw(ctx, input); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Commit(ctx, input.TenantID, input.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.CloseBetting(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early CloseBetting error = %v, want ErrInvalidTransition", err)
		}
	})

	t.Run("reveal waits for draw time", func(t *testing.T) {
		input := validDrawInput()
		input.ID = "draw-future-draw"
		input.RoundNo = 13
		input.BettingOpensAt = dbNow.Add(-3 * time.Hour)
		input.BettingClosesAt = dbNow.Add(-2 * time.Hour)
		input.DrawAt = dbNow.Add(time.Hour)
		if _, err := env.store.CreateDraw(ctx, input); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Commit(ctx, input.TenantID, input.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.CloseBetting(ctx, input.TenantID, input.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Reveal(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early Reveal error = %v, want ErrInvalidTransition", err)
		}
	})
}

func TestLifecycleTimeGatesAlsoApplyToIdempotentCalls(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	var dbNow time.Time
	if err := env.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	insertInState := func(t *testing.T, input CreateDrawInput, status Status) {
		t.Helper()
		serverSeed := strings.Repeat("3", 64)
		nonce := strings.Repeat("4", 32)
		commitment := computeCommitment(input, serverSeed, nonce)
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access='on'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO draws
				(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
				 betting_opens_at, betting_closes_at, draw_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			input.ID, input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo,
			status, commitment, input.BettingOpensAt, input.BettingClosesAt, input.DrawAt); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO draw_results (draw_id,result,server_seed,nonce,commitment) VALUES ($1,$2,$3,$4,$5)`,
			input.ID, input.Result, serverSeed, nonce, commitment); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("idempotent commit", func(t *testing.T) {
		input := validDrawInput()
		input.ID, input.RoundNo = "draw-idempotent-open", 21
		input.BettingOpensAt = dbNow.Add(time.Hour)
		input.BettingClosesAt = dbNow.Add(2 * time.Hour)
		input.DrawAt = dbNow.Add(3 * time.Hour)
		insertInState(t, input, StatusBettingOpen)
		if _, err := env.store.Commit(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early idempotent Commit error = %v", err)
		}
	})
	t.Run("idempotent close", func(t *testing.T) {
		input := validDrawInput()
		input.ID, input.RoundNo = "draw-idempotent-close", 22
		input.BettingClosesAt = dbNow.Add(time.Hour)
		input.DrawAt = dbNow.Add(2 * time.Hour)
		insertInState(t, input, StatusBettingClosed)
		if _, err := env.store.CloseBetting(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early idempotent CloseBetting error = %v", err)
		}
	})
	t.Run("idempotent reveal", func(t *testing.T) {
		input := validDrawInput()
		input.ID, input.RoundNo = "draw-idempotent-reveal", 23
		input.DrawAt = dbNow.Add(time.Hour)
		insertInState(t, input, StatusResultPublished)
		if _, err := env.store.Reveal(ctx, input.TenantID, input.ID); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("early idempotent Reveal error = %v", err)
		}
	})
}

func TestDrawIdentityCommitmentAndTimesAreImmutable(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	updates := []string{
		`id = 'draw-renamed'`,
		`tenant_id = 'tenant-2'`,
		`game_id = 'roulette'`,
		`table_id = 'table-2'`,
		`period_no = period_no + 1`,
		`round_no = round_no + 1`,
		`commitment = repeat('f', 64)`,
		`betting_opens_at = betting_opens_at + interval '1 second'`,
		`betting_closes_at = betting_closes_at + interval '1 second'`,
		`draw_at = draw_at + interval '1 second'`,
		`created_at = created_at + interval '1 second'`,
	}
	for _, update := range updates {
		if _, err := env.pool.Exec(ctx, `UPDATE draws SET `+update+` WHERE id='draw-1'`); err == nil {
			t.Errorf("immutable draw UPDATE succeeded: %s", update)
		}
	}
}

func TestRevealRejectsCommitmentMismatchAndRollsBack(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	input := validDrawInput()
	serverSeed := strings.Repeat("1", 64)
	nonce := strings.Repeat("2", 32)
	commitment := strings.Repeat("a", 64)
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO draws
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at)
		VALUES ($1,$2,$3,$4,$5,$6,'betting_closed',$7,$8,$9,$10)`,
		input.ID, input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo,
		commitment, input.BettingOpensAt, input.BettingClosesAt, input.DrawAt); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO draw_results (draw_id, result, server_seed, nonce, commitment)
		VALUES ($1,$2,$3,$4,$5)`, input.ID, input.Result, serverSeed, nonce, commitment); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	revealed, err := env.store.Reveal(ctx, input.TenantID, input.ID)
	if err == nil {
		t.Fatalf("Reveal returned mismatched commitment: %+v", revealed)
	}
	if revealed.Result != "" || revealed.ServerSeed != "" || revealed.Nonce != "" {
		t.Fatalf("failed Reveal leaked sealed result: %+v", revealed)
	}
	draw, err := env.store.GetDraw(ctx, input.TenantID, input.ID)
	if err != nil {
		t.Fatal(err)
	}
	if draw.Status != StatusBettingClosed || draw.RevealedAt != nil {
		t.Fatalf("failed Reveal did not roll back: %+v", draw)
	}
}

func TestVoidFailsClosedWithoutRefunder(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Void(ctx, "tenant-1", "draw-1", "operator cancellation"); err == nil {
		t.Fatal("Void succeeded without a configured Refunder")
	}
	draw, err := env.store.GetDraw(ctx, "tenant-1", "draw-1")
	if err != nil {
		t.Fatal(err)
	}
	if draw.Status != StatusUpcoming {
		t.Fatalf("failed Void changed status to %q", draw.Status)
	}
}

type noopRefunder struct{}

func (noopRefunder) RefundDraw(context.Context, pgx.Tx, Draw, string) error { return nil }

type testRefunder struct {
	calls          int
	failAfterWrite error
}

func (r *testRefunder) RefundDraw(ctx context.Context, tx pgx.Tx, draw Draw, reason string) error {
	r.calls++
	if _, err := tx.Exec(ctx, `INSERT INTO draw_refund_intents (draw_id, reason) VALUES ($1, $2)`, draw.ID, reason); err != nil {
		return err
	}
	return r.failAfterWrite
}

func setupRefundIntentTable(t *testing.T, env drawTestEnv) {
	t.Helper()
	if _, err := env.pool.Exec(context.Background(), `CREATE TABLE draw_refund_intents (draw_id text PRIMARY KEY, reason text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

func TestVoidWritesRefundIntentInSameTransactionAndIsIdempotent(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	setupRefundIntentTable(t, env)
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	refunder := &testRefunder{}
	store := env.store.WithRefunder(refunder)
	voided, err := store.Void(ctx, "tenant-1", "draw-1", "operator cancellation")
	if err != nil {
		t.Fatalf("Void: %v", err)
	}
	if voided.Status != StatusVoided || refunder.calls != 1 {
		t.Fatalf("void status/calls = %q/%d", voided.Status, refunder.calls)
	}
	var reason string
	if err := env.pool.QueryRow(ctx, `SELECT reason FROM draw_refund_intents WHERE draw_id='draw-1'`).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != "operator cancellation" {
		t.Fatalf("refund reason = %q", reason)
	}
	if _, err := store.Void(ctx, "tenant-1", "draw-1", "operator cancellation"); err != nil {
		t.Fatalf("idempotent Void: %v", err)
	}
	if refunder.calls != 1 {
		t.Fatalf("idempotent Void called Refunder %d times", refunder.calls)
	}
}

func TestVoidRollsBackStatusWhenRefundIntentFails(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	setupRefundIntentTable(t, env)
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	refundErr := errors.New("refund intent unavailable")
	refunder := &testRefunder{failAfterWrite: refundErr}
	store := env.store.WithRefunder(refunder)
	if _, err := store.Void(ctx, "tenant-1", "draw-1", "operator cancellation"); !errors.Is(err, refundErr) {
		t.Fatalf("Void error = %v, want refund error", err)
	}
	draw, err := env.store.GetDraw(ctx, "tenant-1", "draw-1")
	if err != nil {
		t.Fatal(err)
	}
	if draw.Status != StatusUpcoming || draw.VoidedAt != nil || draw.VoidReason != nil {
		t.Fatalf("Void did not roll back: %+v", draw)
	}
	var count int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM draw_refund_intents WHERE draw_id='draw-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("refund intent committed after failed Void: %d", count)
	}
}

func TestResultTableIsInsertOnly(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{
		`UPDATE draw_results SET result = 'tampered' WHERE draw_id = 'draw-1'`,
		`DELETE FROM draw_results WHERE draw_id = 'draw-1'`,
	} {
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, mutation); err == nil {
			t.Fatalf("draw_results mutation succeeded: %s", mutation)
		}
		_ = tx.Rollback(ctx)
	}
	var result string
	if err := readSealedResultWithVaultAccess(ctx, env, "draw-1", &result, new(string), new(string), new(string)); err != nil {
		t.Fatal(err)
	}
	if result != validDrawInput().Result {
		t.Fatalf("immutable result changed to %q", result)
	}
}

func TestResultTableRequiresLocalVaultAccess(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("w43_draw_reader_%d", os.Getpid())
	if _, err := env.pool.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s NOLOGIN`, role)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := env.pool.Exec(context.Background(), fmt.Sprintf(`DROP OWNED BY %s; DROP ROLE %s`, role, role)); err != nil {
			t.Errorf("drop reader role: %v", err)
		}
	})
	if _, err := env.pool.Exec(ctx, fmt.Sprintf(`GRANT USAGE ON SCHEMA %s TO %s; GRANT SELECT ON draw_results TO %s`, env.store.schema, role, role)); err != nil {
		t.Fatal(err)
	}
	var result string
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, role)); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT result FROM draw_results WHERE draw_id='draw-1'`).Scan(&result); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ordinary result query error = %v, want no rows", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var forced bool
	if err := env.pool.QueryRow(ctx, `SELECT relforcerowsecurity FROM pg_class WHERE oid='draw_results'::regclass`).Scan(&forced); err != nil {
		t.Fatal(err)
	}
	if !forced {
		t.Fatal("draw_results does not have FORCE ROW LEVEL SECURITY")
	}
	tx, err = env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, role)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT result FROM draw_results WHERE draw_id='draw-1'`).Scan(&result); err != nil {
		t.Fatalf("vault transaction read: %v", err)
	}
	if result != validDrawInput().Result {
		t.Fatalf("vault result = %q", result)
	}
}

func readSealedResultWithVaultAccess(ctx context.Context, env drawTestEnv, drawID string, result, serverSeed, nonce, commitment *string) error {
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT result, server_seed, nonce, commitment FROM draw_results WHERE draw_id=$1`, drawID).Scan(result, serverSeed, nonce, commitment); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestVaultPreviewPasswordWatermarkAndAudit(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{
		PasswordHash: testVaultHash("correct horse battery staple"),
		MaxAttempts:  3,
		Lockout:      time.Minute,
		WatermarkTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	request := VaultRequest{
		Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", IP: "203.0.113.9:443",
		Reason: "pre-draw operational review", Password: "wrong password",
	}
	if _, err := vault.Preview(ctx, request); !errors.Is(err, ErrVaultPassword) {
		t.Fatalf("wrong password error = %v, want ErrVaultPassword", err)
	}
	request.Password = "correct horse battery staple"
	preview, err := vault.Preview(ctx, request)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if preview.Result != validDrawInput().Result || preview.ServerSeed == "" || preview.Nonce == "" {
		t.Fatalf("vault preview = %+v", preview)
	}
	if preview.Watermark.TTLSeconds != 60 || preview.Watermark.ExpiresAt.Sub(preview.Watermark.IssuedAt) != time.Minute {
		t.Fatalf("watermark = %+v, want 60 seconds", preview.Watermark)
	}
	if !strings.Contains(preview.Watermark.Text, "ops-7") || !strings.Contains(preview.Watermark.Text, "draw-1") {
		t.Fatalf("watermark lacks actor/draw binding: %q", preview.Watermark.Text)
	}

	var actor, drawID, ip, reason, outcome string
	var accessedAt time.Time
	var expiresAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT actor, draw_id, accessed_at, ip, reason, outcome, watermark_expires_at FROM draw_vault_audits ORDER BY id DESC LIMIT 1`).Scan(&actor, &drawID, &accessedAt, &ip, &reason, &outcome, &expiresAt); err != nil {
		t.Fatalf("read vault audit: %v", err)
	}
	if actor != "ops-7" || drawID != "draw-1" || ip != "203.0.113.9" || reason != request.Reason || outcome != "success" || accessedAt.IsZero() || expiresAt == nil {
		t.Fatalf("audit = (%q, %q, %v, %q, %q, %q, %v)", actor, drawID, accessedAt, ip, reason, outcome, expiresAt)
	}
}

func TestVaultAuditIsAppendOnly(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{PasswordHash: testVaultHash("password")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Preview(ctx, VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", Reason: "review", Password: "password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE draw_vault_audits SET outcome='success'`); err == nil {
		t.Fatal("UPDATE draw_vault_audits succeeded")
	}
	if _, err := env.pool.Exec(ctx, `DELETE FROM draw_vault_audits`); err == nil {
		t.Fatal("DELETE draw_vault_audits succeeded")
	}
	if _, err := env.pool.Exec(ctx, `TRUNCATE draw_vault_audits`); err == nil {
		t.Fatal("TRUNCATE draw_vault_audits succeeded")
	}
}

func TestVaultWatermarkIsAlwaysSixtySeconds(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{
		PasswordHash: testVaultHash("password"), WatermarkTTL: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := vault.Preview(ctx, VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", Reason: "review", Password: "password"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Watermark.TTLSeconds != 60 || preview.Watermark.ExpiresAt.Sub(preview.Watermark.IssuedAt) != time.Minute {
		t.Fatalf("watermark = %+v, want fixed 60 seconds", preview.Watermark)
	}
}

func TestVaultLocksAfterRepeatedFailures(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{
		PasswordHash: testVaultHash("right-password"), MaxAttempts: 2, Lockout: time.Hour, WatermarkTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	request := VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", IP: "203.0.113.9", Reason: "review", Password: "wrong"}
	for i := 0; i < 2; i++ {
		if _, err := vault.Preview(ctx, request); !errors.Is(err, ErrVaultPassword) {
			t.Fatalf("attempt %d error = %v, want ErrVaultPassword", i+1, err)
		}
	}
	request.Password = "right-password"
	if _, err := vault.Preview(ctx, request); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("locked preview error = %v, want ErrVaultLocked", err)
	}
}

func TestVaultRateLimitPersistsAcrossInstancesAndBindsActorAndIP(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	cfg := VaultConfig{PasswordHash: testVaultHash("right-password"), MaxAttempts: 2, Lockout: time.Hour}
	first, err := NewVault(env.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewVault(env.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	third, err := NewVault(env.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	request := VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", IP: "203.0.113.9", Reason: "review", Password: "wrong"}
	if _, err := first.Preview(ctx, request); !errors.Is(err, ErrVaultPassword) {
		t.Fatalf("first instance error = %v", err)
	}
	if _, err := second.Preview(ctx, request); !errors.Is(err, ErrVaultPassword) {
		t.Fatalf("second instance error = %v", err)
	}
	request.Password = "right-password"
	if _, err := third.Preview(ctx, request); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("new instance ignored persisted lock: %v", err)
	}

	request.IP = "203.0.113.10"
	if _, err := third.Preview(ctx, request); err != nil {
		t.Fatalf("same actor from another IP should have an independent bucket: %v", err)
	}
	request.IP = "203.0.113.9"
	request.Actor = "ops-8"
	if _, err := third.Preview(ctx, request); err != nil {
		t.Fatalf("another actor from locked IP should have an independent bucket: %v", err)
	}
}

func TestVaultRateLimitDefaultsAreFiveAttemptsForFifteenMinutes(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{PasswordHash: testVaultHash("right-password")})
	if err != nil {
		t.Fatal(err)
	}
	request := VaultRequest{Actor: "ops-default", TenantID: "tenant-1", DrawID: "draw-1", IP: "203.0.113.11", Reason: "review", Password: "wrong"}
	for i := 0; i < 5; i++ {
		if _, err := vault.Preview(ctx, request); !errors.Is(err, ErrVaultPassword) {
			t.Fatalf("attempt %d error = %v, want ErrVaultPassword", i+1, err)
		}
	}
	if _, err := vault.Preview(ctx, request); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("sixth attempt error = %v, want ErrVaultLocked", err)
	}
	var attempts int
	var lockedUntil time.Time
	if err := env.pool.QueryRow(ctx, `SELECT failed_attempts, locked_until FROM draw_vault_rate_limits WHERE actor=$1 AND ip=$2`, request.Actor, request.IP).Scan(&attempts, &lockedUntil); err != nil {
		t.Fatal(err)
	}
	if attempts != 5 {
		t.Fatalf("failed_attempts = %d, want 5", attempts)
	}
	remaining := time.Until(lockedUntil)
	if remaining < 14*time.Minute || remaining > 15*time.Minute {
		t.Fatalf("lockout remaining = %v, want approximately 15 minutes", remaining)
	}
}

func TestConcurrentCloseBettingIsIdempotent(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Commit(ctx, "tenant-1", "draw-1"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := env.store.CloseBetting(ctx, "tenant-1", "draw-1")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent CloseBetting: %v", err)
		}
	}
	var status Status
	if err := env.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id = 'draw-1'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusBettingClosed {
		t.Fatalf("status = %q, want %q", status, StatusBettingClosed)
	}
}

func verifyTestCommitment(input CreateDrawInput, serverSeed, nonce, commitment string) bool {
	seed, err := hex.DecodeString(serverSeed)
	if err != nil {
		return false
	}
	message := fmt.Sprintf("bcgame-draw-v1\n%s\n%s\n%s\n%d\n%d\n%s\n%s", input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo, nonce, input.Result)
	mac := hmac.New(sha256.New, seed)
	_, _ = mac.Write([]byte(message))
	return hmac.Equal(mac.Sum(nil), mustHex(commitment))
}

func mustHex(value string) []byte {
	decoded, _ := hex.DecodeString(value)
	return decoded
}

func testVaultHash(password string) string {
	salt := []byte("w43-vault-salt")
	hash := argon2.IDKey([]byte(password), salt, 1, 1024, 1, 16)
	return fmt.Sprintf("$argon2id$v=%d$m=1024,t=1,p=1$%s$%s", argon2.Version,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash))
}

func TestVaultPreviewRejectsCommitmentMismatch(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	input := validDrawInput()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draws
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at)
		VALUES ($1,$2,$3,$4,$5,$6,'upcoming',$7,$8,$9,$10)`,
		input.ID, input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo,
		strings.Repeat("a", 64), input.BettingOpensAt, input.BettingClosesAt, input.DrawAt); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draw_results (draw_id, result, server_seed, nonce, commitment)
		VALUES ($1,$2,$3,$4,$5)`, input.ID, input.Result, strings.Repeat("b", 64), strings.Repeat("c", 32), strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{PasswordHash: testVaultHash("password")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Preview(ctx, VaultRequest{
		Actor: "ops-7", TenantID: input.TenantID, DrawID: input.ID, Reason: "review", Password: "password",
	}); err == nil {
		t.Fatal("vault preview must reject a result that does not match the published commitment")
	}
}

func TestVaultRejectsMissingConfigurationAndReason(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	vault, err := NewVault(env.store, VaultConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Preview(ctx, VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", Reason: "review", Password: "anything"}); !errors.Is(err, ErrVaultNotConfigured) {
		t.Fatalf("unconfigured vault error = %v", err)
	}
	vault, err = NewVault(env.store, VaultConfig{PasswordHash: testVaultHash("password"), WatermarkTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Preview(ctx, VaultRequest{Actor: "ops-7", TenantID: "tenant-1", DrawID: "draw-1", Password: "password"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing reason error = %v", err)
	}
}

func TestGetDrawMissingAndTenantIsolation(t *testing.T) {
	env := setupDrawTest(t)
	ctx := context.Background()
	if _, err := env.store.GetDraw(ctx, "tenant-1", "missing"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing draw error = %v, want pgx.ErrNoRows", err)
	}
	if _, err := env.store.CreateDraw(ctx, validDrawInput()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.GetDraw(ctx, "tenant-2", "draw-1"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant draw error = %v, want pgx.ErrNoRows", err)
	}
}
