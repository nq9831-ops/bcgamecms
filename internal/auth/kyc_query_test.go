package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestListKYCOrdersFiltersAndPaginates(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	u1 := registerUser(t, s, "t1", "alice")
	u2 := registerUser(t, s, "t1", "bobby")
	u3 := registerUser(t, s, "t2", "carol")
	r1, err := s.store.SubmitKYCWithFiles(ctx, "t1", u1, 1, "ID_CARD", "doc-a", "Alice", "", "", "")
	if err != nil {
		t.Fatalf("submit r1: %v", err)
	}
	r2, err := s.store.SubmitKYCWithFiles(ctx, "t1", u2, 2, "PASSPORT", "doc-b", "Bobby", "", "", "")
	if err != nil {
		t.Fatalf("submit r2: %v", err)
	}
	r3, err := s.store.SubmitKYCWithFiles(ctx, "t2", u3, 1, "ID_CARD", "doc-a", "Carol", "", "", "")
	if err != nil {
		t.Fatalf("submit r3: %v", err)
	}
	for id, createdAt := range map[string]time.Time{
		r1: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC),
		r2: time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC),
		r3: time.Date(2026, 1, 1, 0, 0, 4, 0, time.UTC),
	} {
		if _, err := s.store.pool.Exec(ctx, `UPDATE kyc_records SET created_at = $2 WHERE id = $1`, id, createdAt); err != nil {
			t.Fatalf("set created_at: %v", err)
		}
	}

	first, err := s.store.ListKYC(ctx, "t1", 1, "", 1)
	if err != nil {
		t.Fatalf("list first: %v", err)
	}
	if len(first) != 1 || first[0].ID != r2 || first[0].DocType != "PASSPORT" || first[0].Level != 2 {
		t.Fatalf("first page = %+v", first)
	}
	cursorJSON, err := json.Marshal(struct {
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
	}{CreatedAt: first[0].CreatedAt, ID: first[0].ID})
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	cursor := base64.RawURLEncoding.EncodeToString(cursorJSON)
	second, err := s.store.ListKYC(ctx, "t1", 1, cursor, 1)
	if err != nil {
		t.Fatalf("list second: %v", err)
	}
	if len(second) != 1 || second[0].ID != r1 {
		t.Fatalf("second page = %+v", second)
	}
	all, err := s.store.ListKYC(ctx, "t1", 0, "", 0)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 2 || all[0].ID != r2 || all[1].ID != r1 {
		t.Fatalf("all page = %+v", all)
	}
	other, err := s.store.ListKYC(ctx, "t2", 1, "", 50)
	if err != nil {
		t.Fatalf("list other tenant: %v", err)
	}
	if len(other) != 1 || other[0].ID != r3 || !other[0].CrossTenantHit {
		t.Fatalf("cross-tenant page = %+v", other)
	}
	if _, err := s.store.ListKYC(ctx, "t1", 1, "not-a-cursor", 50); err == nil {
		t.Fatal("ListKYC accepted an invalid cursor")
	}
}

func TestListKYCLimitDefaultsAndCaps(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, created_at)
		SELECT 'bulk-' || lpad(i::text, 3, '0'), 't1', $1, 1, 'ID_CARD',
			decode(md5(i::text), 'hex'), decode(md5(i::text), 'hex'),
			decode(md5('name-' || i::text), 'hex'), 1, now() + i * interval '1 second'
		FROM generate_series(1, 201) AS i`, userID); err != nil {
		t.Fatalf("seed bulk kyc: %v", err)
	}
	items, err := s.store.ListKYC(ctx, "t1", 1, "", 0)
	if err != nil {
		t.Fatalf("default limit: %v", err)
	}
	if len(items) != 50 {
		t.Fatalf("default limit returned %d rows, want 50", len(items))
	}
	items, err = s.store.ListKYC(ctx, "t1", 1, "", 500)
	if err != nil {
		t.Fatalf("capped limit: %v", err)
	}
	if len(items) != 200 {
		t.Fatalf("capped limit returned %d rows, want 200", len(items))
	}
	if items[0].ID != fmt.Sprintf("bulk-%03d", 201) {
		t.Fatalf("newest id = %q, want bulk-201", items[0].ID)
	}
}
