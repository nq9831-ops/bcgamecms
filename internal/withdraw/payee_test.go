package withdraw

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"sync"
	"testing"
)

func setupPayeeVerification(t *testing.T) *Store {
	t.Helper()
	s, _ := setupWithdraw(t)
	runMigration(t, s.pool, "../../db/withdraw/migrations/004_payee_verifications.sql")
	return s
}

func TestCreatePayeeMasksAndHashes(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()

	p, err := s.CreatePayee(ctx, "t1", "u1", "张三", "6222021234567890", "bank")
	if err != nil {
		t.Fatalf("CreatePayee: %v", err)
	}
	if p.ID == "" || p.UserID != "u1" || p.Method != "bank" || p.Verified || p.CreatedAt.IsZero() {
		t.Fatalf("payee = %+v", p)
	}
	if p.NameMasked != "张*" || p.AccountMasked != "62**********7890" {
		t.Fatalf("masks = %q/%q", p.NameMasked, p.AccountMasked)
	}
	var nameHash, accountHash []byte
	var method string
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT name_hash, account_no_hash, method, status FROM payee_accounts WHERE id = $1`, p.ID).
		Scan(&nameHash, &accountHash, &method, &status); err != nil {
		t.Fatal(err)
	}
	wantName := sha256.Sum256([]byte("张三"))
	wantAccount := sha256.Sum256([]byte("6222021234567890"))
	if string(nameHash) != string(wantName[:]) || string(accountHash) != string(wantAccount[:]) {
		t.Fatal("payee hashes must be raw SHA-256 of name and account number")
	}
	if method != "bank" || status != 1 {
		t.Fatalf("method/status = %q/%d", method, status)
	}
}

func TestCreatePayeeMasksShortAndUnicodeValues(t *testing.T) {
	s := setupPayeeVerification(t)
	cases := []struct {
		name, account, wantName, wantAccount string
	}{
		{"王", "1234", "王*", "****"},
		{"欧阳娜娜", "123456", "欧*", "******"},
		{"Bob", "1234567", "B*", "12*4567"},
		{"Alice", "abcdefgh", "A*", "ab**efgh"},
	}
	for i, tc := range cases {
		p, err := s.CreatePayee(context.Background(), "t1", "u1", tc.name, tc.account, "usdt")
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if p.NameMasked != tc.wantName || p.AccountMasked != tc.wantAccount {
			t.Errorf("case %d masks = %q/%q, want %q/%q", i, p.NameMasked, p.AccountMasked, tc.wantName, tc.wantAccount)
		}
	}
}

func TestCreatePayeeRejectsInvalidInput(t *testing.T) {
	s := setupPayeeVerification(t)
	cases := []struct{ name, account, method string }{
		{"", "account-1", "bank"},
		{"   ", "account-1", "bank"},
		{"Alice", "", "bank"},
		{"Alice", "account-1", ""},
		{"Alice", "account-1", "cash"},
	}
	for i, tc := range cases {
		if _, err := s.CreatePayee(context.Background(), "t1", "u1", tc.name, tc.account, tc.method); !errors.Is(err, ErrInvalidPayee) {
			t.Errorf("case %d error = %v, want ErrInvalidPayee", i, err)
		}
	}
	var count int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM payee_accounts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid inputs created %d payees", count)
	}
}

func TestCreatePayeeIdempotentByAccount(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	first, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "alipay")
	if err != nil {
		t.Fatalf("duplicate must return existing payee: %v", err)
	}
	if second.ID != first.ID || second.Method != "bank" {
		t.Fatalf("duplicate = %+v, want original %+v", second, first)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payee_accounts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("payee count = %d, want 1", count)
	}
	if err := s.DeletePayee(ctx, "t1", "u1", first.ID); err != nil {
		t.Fatal(err)
	}
	third, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil || third.ID != first.ID || third.Verified {
		t.Fatalf("duplicate after delete = %+v, %v; want existing record", third, err)
	}
}

func TestCreatePayeeScopesIdempotencyByTenantAndUser(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	owners := [][2]string{{"t1", "u1"}, {"t1", "u2"}, {"t2", "u1"}}
	ids := make(map[string]bool)
	for _, owner := range owners {
		p, err := s.CreatePayee(ctx, owner[0], owner[1], "Alice", "shared-account", "bank")
		if err != nil {
			t.Fatal(err)
		}
		if ids[p.ID] {
			t.Fatalf("payee ID %q reused across owners", p.ID)
		}
		ids[p.ID] = true
	}
}

func TestListPayeesFiltersOwnerTenantStatusAndOrders(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	first, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreatePayee(ctx, "t1", "u1", "Bob", "account-2", "wechat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePayee(ctx, "t1", "u2", "Carol", "account-3", "alipay"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePayee(ctx, "t2", "u1", "Dave", "account-4", "usdt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET created_at = now() - interval '1 day' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListPayees(ctx, "t1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != second.ID || items[1].ID != first.ID {
		t.Fatalf("ListPayees = %+v, want newest first and only owner's active payees", items)
	}
	if err := s.DeletePayee(ctx, "t1", "u1", second.ID); err != nil {
		t.Fatal(err)
	}
	items, err = s.ListPayees(ctx, "t1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != first.ID {
		t.Fatalf("ListPayees after delete = %+v", items)
	}
}

func TestDeletePayeeEnforcesOwnership(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][3]string{{"t1", "u2", p.ID}, {"t2", "u1", p.ID}, {"t1", "u1", "missing"}} {
		if err := s.DeletePayee(ctx, ids[0], ids[1], ids[2]); !errors.Is(err, ErrPayeeNotFound) {
			t.Errorf("DeletePayee(%v) = %v, want ErrPayeeNotFound", ids, err)
		}
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM payee_accounts WHERE id = $1`, p.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 1 {
		t.Fatal("unauthorized delete changed payee status")
	}
	if err := s.DeletePayee(ctx, "t1", "u1", p.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePayee(ctx, "t1", "u1", p.ID); !errors.Is(err, ErrPayeeNotFound) {
		t.Fatalf("repeat delete = %v, want ErrPayeeNotFound", err)
	}
}

func TestCreateWithdrawalRejectsIneligiblePayees(t *testing.T) {
	cases := []struct {
		name              string
		tenant, user      string
		verified          bool
		status            int16
		deleteBeforeOrder bool
	}{
		{"other user", "t1", "u2", true, 1, false},
		{"other tenant", "t2", "u1", true, 1, false},
		{"unverified", "t1", "u1", false, 1, false},
		{"deleted status", "t1", "u1", true, 2, false},
		{"soft deleted", "t1", "u1", true, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, lg := setupWithdraw(t)
			ctx := context.Background()
			walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET verified = $1, status = $2 WHERE id = $3`, tc.verified, tc.status, p.ID); err != nil {
				t.Fatal(err)
			}
			if tc.deleteBeforeOrder {
				if err := s.DeletePayee(ctx, "t1", "u1", p.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.CreateWithdrawalOrder(ctx, lg, tc.tenant, tc.user, p.ID, "CNY", 1000, 0, "key"); !errors.Is(err, ErrPayeeNotFound) {
				t.Fatalf("CreateWithdrawalOrder = %v, want ErrPayeeNotFound", err)
			}
			_, frozen, _, _, err := lg.GetBalance(ctx, walletID)
			if err != nil {
				t.Fatal(err)
			}
			if frozen != 0 {
				t.Fatalf("frozen = %d, want 0", frozen)
			}
			var orders int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders`).Scan(&orders); err != nil {
				t.Fatal(err)
			}
			if orders != 0 {
				t.Fatalf("orders = %d, want 0", orders)
			}
		})
	}
}

func TestCreateWithdrawalRejectsIneligiblePayeeOnIdempotentRetry(t *testing.T) {
	cases := []struct {
		name     string
		userID   string
		verified bool
		status   int16
	}{
		{"other user", "u2", true, 1},
		{"unverified", "u1", false, 1},
		{"deleted", "u1", true, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, lg := setupWithdraw(t)
			ctx := context.Background()
			walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET verified = true WHERE id = $1`, p.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", p.ID, "CNY", 1000, 0, "w-key-retry"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET verified = $1, status = $2 WHERE id = $3`, tc.verified, tc.status, p.ID); err != nil {
				t.Fatal(err)
			}

			if _, err := s.CreateWithdrawalOrder(ctx, lg, "t1", tc.userID, p.ID, "CNY", 1000, 0, "w-key-retry"); !errors.Is(err, ErrPayeeNotFound) {
				t.Fatalf("idempotent retry = %v, want ErrPayeeNotFound", err)
			}
			_, frozen, _, _, err := lg.GetBalance(ctx, walletID)
			if err != nil {
				t.Fatal(err)
			}
			if frozen != 1000 {
				t.Fatalf("frozen = %d, want original 1000", frozen)
			}
			var orders int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders`).Scan(&orders); err != nil {
				t.Fatal(err)
			}
			if orders != 1 {
				t.Fatalf("orders = %d, want original order only", orders)
			}
		})
	}
}

func TestPayeeDisplayMigrationReplay(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	path := "../../db/withdraw/migrations/003_payee_display.sql"
	for i := 0; i < 2; i++ {
		runMigration(t, s.pool, path)
	}
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePayee(ctx, "t1", "u1", p.ID); err != nil {
		t.Fatal(err)
	}

	replay := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w12_withdraw_replay")
	t.Cleanup(replay.Close)
	if _, err := replay.Exec(ctx, "DROP SCHEMA IF EXISTS w12_withdraw_replay CASCADE; CREATE SCHEMA w12_withdraw_replay; SET search_path = w12_withdraw_replay;"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = replay.Exec(context.Background(), "DROP SCHEMA IF EXISTS w12_withdraw_replay CASCADE")
	})
	for _, name := range []string{"001_init.sql", "002_payout.sql", "003_payee_display.sql", "004_payee_verifications.sql", "004_payee_verifications.sql"} {
		b, err := os.ReadFile("../../db/withdraw/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := replay.Exec(ctx, string(b)); err != nil {
			t.Fatalf("replay %s: %v", name, err)
		}
		if name == "001_init.sql" {
			if _, err := replay.Exec(ctx, `
				INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
				VALUES ('legacy-payee', 't1', 'u1', $1, $2, true)`, []byte("alice"), []byte("acct-1")); err != nil {
				t.Fatal(err)
			}
		}
	}
	var method, nameMasked, accountMasked string
	var status int16
	if err := replay.QueryRow(ctx, `
		SELECT method, name_masked, account_masked, status
		FROM payee_accounts WHERE id = 'legacy-payee'`).Scan(&method, &nameMasked, &accountMasked, &status); err != nil {
		t.Fatal(err)
	}
	if method != "bank" || nameMasked != "" || accountMasked != "" || status != 1 {
		t.Fatalf("legacy payee defaults = %q/%q/%q/%d", method, nameMasked, accountMasked, status)
	}
}

func TestSubmitPayeeVerificationPersistsPendingAndIsIdempotent(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}

	id, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
	if err != nil {
		t.Fatalf("SubmitPayeeVerification: %v", err)
	}
	if id == "" {
		t.Fatal("empty verification ID")
	}
	got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.TenantID != "t1" || got.PayeeID != p.ID || got.UserID != "u1" || got.Status != 1 || got.SubmittedAt.IsZero() {
		t.Fatalf("verification = %+v", got)
	}
	if got.ReviewedAt != nil || got.ReviewerID != nil || got.RejectCode != nil {
		t.Fatalf("pending review fields = %+v", got)
	}
	assertPayeeVerified(t, s, p.ID, false)

	duplicate, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
	if err != nil || duplicate != id {
		t.Fatalf("duplicate = %q, %v; want %q", duplicate, err, id)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payee_verifications`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("verification count = %d, want 1", count)
	}
}

func TestSubmitPayeeVerificationRejectsMissingForeignUnownedAndDeletedPayees(t *testing.T) {
	cases := []struct {
		name, tenant, user, payee string
		deleted                   bool
	}{
		{"missing", "t1", "u1", "missing", false},
		{"non-owner", "t1", "u2", "payee", false},
		{"foreign tenant", "t2", "u1", "payee", false},
		{"deleted", "t1", "u1", "payee", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := setupPayeeVerification(t)
			ctx := context.Background()
			p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
			if err != nil {
				t.Fatal(err)
			}
			payeeID := p.ID
			if tc.payee == "missing" {
				payeeID = tc.payee
			}
			if tc.deleted {
				if err := s.DeletePayee(ctx, "t1", "u1", p.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.SubmitPayeeVerification(ctx, tc.tenant, tc.user, payeeID); !errors.Is(err, ErrPayeeNotFound) {
				t.Fatalf("SubmitPayeeVerification = %v, want ErrPayeeNotFound", err)
			}
			var count int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payee_verifications`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("rejected submit created %d verifications", count)
			}
		})
	}
}

func TestSubmitPayeeVerificationConcurrentDuplicateReturnsSameID(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	const workers = 6
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
			ids <- id
			errs <- err
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent submit: %v", err)
		}
	}
	var id string
	count := 0
	for got := range ids {
		count++
		if id == "" {
			id = got
		}
		if got != id {
			t.Fatalf("concurrent IDs = %q and %q", got, id)
		}
	}
	if count != workers || id == "" {
		t.Fatalf("concurrent results = %d IDs, first %q", count, id)
	}
	var rows int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payee_verifications`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("verification count = %d, want 1", rows)
	}
}

func TestReviewPayeeVerificationApprovesAndRejectsRepeatedReview(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-1", true, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Status != 2 || got.ReviewedAt == nil || got.ReviewedAt.IsZero() || got.ReviewerID == nil || *got.ReviewerID != "admin-1" || got.RejectCode != nil {
		t.Fatalf("approved verification = %+v", got)
	}
	assertPayeeVerified(t, s, p.ID, true)
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-2", true, ""); !errors.Is(err, ErrPayeeVerificationNotPending) {
		t.Fatalf("repeated approve = %v, want ErrPayeeVerificationNotPending", err)
	}
	assertPayeeVerified(t, s, p.ID, true)
}

func TestReviewPayeeVerificationRejectsAndRevokesVerified(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET verified = true WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	id, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-1", false, "DOCUMENT_BLURRY"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Status != 3 || got.ReviewedAt == nil || got.ReviewedAt.IsZero() || got.ReviewerID == nil || *got.ReviewerID != "admin-1" || got.RejectCode == nil || *got.RejectCode != "DOCUMENT_BLURRY" {
		t.Fatalf("rejected verification = %+v", got)
	}
	assertPayeeVerified(t, s, p.ID, false)
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-2", false, "OTHER"); !errors.Is(err, ErrPayeeVerificationNotPending) {
		t.Fatalf("repeated reject = %v, want ErrPayeeVerificationNotPending", err)
	}
	assertPayeeVerified(t, s, p.ID, false)
}

func TestReviewPayeeVerificationValidatesReviewerAndRejectCode(t *testing.T) {
	cases := []struct {
		name, reviewer, rejectCode string
		approve                    bool
	}{
		{"missing reviewer", "", "DOCUMENT_BLURRY", false},
		{"blank reviewer", "   ", "DOCUMENT_BLURRY", true},
		{"missing reject code", "admin-1", "", false},
		{"blank reject code", "admin-1", "   ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := setupPayeeVerification(t)
			ctx := context.Background()
			p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, tc.reviewer, tc.approve, tc.rejectCode); !errors.Is(err, ErrInvalidPayeeVerification) {
				t.Fatalf("ReviewPayeeVerification = %v, want ErrInvalidPayeeVerification", err)
			}
			got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != 1 || got.ReviewedAt != nil || got.ReviewerID != nil || got.RejectCode != nil {
				t.Fatalf("invalid review changed verification = %+v", got)
			}
			assertPayeeVerified(t, s, p.ID, false)
		})
	}
}

func TestReviewPayeeVerificationRequiresPendingRecord(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-1", true, ""); !errors.Is(err, ErrPayeeVerificationNotPending) {
		t.Fatalf("review without submit = %v, want ErrPayeeVerificationNotPending", err)
	}
}

func TestReviewPayeeVerificationDoesNotApproveDeletedPayee(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePayee(ctx, "t1", "u1", p.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-1", true, ""); !errors.Is(err, ErrPayeeNotFound) {
		t.Fatalf("review deleted payee = %v, want ErrPayeeNotFound", err)
	}
	got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Status != 1 || got.ReviewedAt != nil {
		t.Fatalf("deleted payee verification changed = %+v", got)
	}
	assertPayeeVerified(t, s, p.ID, false)
}

func TestSubmitPayeeVerificationAllowsResubmissionAfterReview(t *testing.T) {
	for _, approve := range []bool{true, false} {
		name := "rejected"
		if approve {
			name = "approved"
		}
		t.Run(name, func(t *testing.T) {
			s := setupPayeeVerification(t)
			ctx := context.Background()
			p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
			if err != nil {
				t.Fatal(err)
			}
			first, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ReviewPayeeVerification(ctx, "t1", p.ID, "admin-1", approve, "DOCUMENT_BLURRY"); err != nil {
				t.Fatal(err)
			}
			second, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if second == "" || second == first {
				t.Fatalf("resubmission ID = %q, previous %q", second, first)
			}
			latest, err := s.GetPayeeVerification(ctx, "t1", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if latest.ID != second || latest.Status != 1 || latest.ReviewedAt != nil {
				t.Fatalf("latest after resubmission = %+v", latest)
			}
			var count int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payee_verifications`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 2 {
				t.Fatalf("verification count = %d, want 2", count)
			}
		})
	}
}

func TestGetPayeeVerificationReturnsLatestAndScopesTenant(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payee_verifications (id, tenant_id, payee_id, user_id, status, submitted_at)
		VALUES
			('v-old', 't1', $1, 'u1', 2, '2026-01-01T00:00:00Z'),
			('v-a', 't1', $1, 'u1', 3, '2026-01-02T00:00:00Z'),
			('v-z', 't1', $1, 'u1', 2, '2026-01-02T00:00:00Z'),
			('v-foreign', 't2', $1, 'u1', 2, '2026-01-03T00:00:00Z')`, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPayeeVerification(ctx, "t1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "v-z" || got.TenantID != "t1" {
		t.Fatalf("latest = %+v, want v-z for t1", got)
	}
	foreign, err := s.GetPayeeVerification(ctx, "t2", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if foreign.ID != "v-foreign" {
		t.Fatalf("foreign latest = %+v", foreign)
	}
	if _, err := s.GetPayeeVerification(ctx, "t3", p.ID); !errors.Is(err, ErrPayeeVerificationNotFound) {
		t.Fatalf("missing verification = %v, want ErrPayeeVerificationNotFound", err)
	}
}

func TestPayeeVerificationMigrationReplayAndConstraints(t *testing.T) {
	s := setupPayeeVerification(t)
	ctx := context.Background()
	path := "../../db/withdraw/migrations/004_payee_verifications.sql"
	runMigration(t, s.pool, path)
	runMigration(t, s.pool, path)
	p, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "account-1", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitPayeeVerification(ctx, "t1", "u1", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payee_verifications (id, tenant_id, payee_id, user_id, status)
		VALUES ('duplicate-pending', 't1', $1, 'u1', 1)`, p.ID); err == nil {
		t.Fatal("second pending verification must violate the partial unique index")
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payee_verifications (id, tenant_id, payee_id, user_id, status)
		VALUES ('invalid-status', 't1', $1, 'u1', 9)`, p.ID); err == nil {
		t.Fatal("invalid status must violate the status CHECK")
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payee_verifications (id, tenant_id, payee_id, user_id, status)
		VALUES ('reviewed', 't1', $1, 'u1', 2)`, p.ID); err != nil {
		t.Fatalf("reviewed record alongside pending record: %v", err)
	}
}

func assertPayeeVerified(t *testing.T, s *Store, payeeID string, want bool) {
	t.Helper()
	var got bool
	if err := s.pool.QueryRow(context.Background(), `SELECT verified FROM payee_accounts WHERE id = $1`, payeeID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("payee verified = %v, want %v", got, want)
	}
}
