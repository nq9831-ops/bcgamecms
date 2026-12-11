package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestCMSPublicRoutesUnmountedWhenSwitchOff proves the default deployment is
// unchanged: with GATEWAY_CMS_PUBLIC_ENABLED off, the user-facing CMS paths do
// not exist on the gateway at all (they fall through to the 404 handler), so a
// client cannot reach them even with a valid session.
func TestCMSPublicRoutesUnmountedWhenSwitchOff(t *testing.T) {
	t.Setenv("GATEWAY_CMS_PUBLIC_ENABLED", "false")
	env := newWiringStack(t)
	for _, path := range []string{
		"/v1/content/home.test",
		"/v1/legal/terms",
		"/v1/media/signed?key=abc",
	} {
		rec := wiringRequest(env, "GET", path, "", "", "")
		if rec.Code != 404 {
			t.Fatalf("switch off: GET %s = %d body=%s, want 404 (unmounted)", path, rec.Code, rec.Body.String())
		}
	}
	rec := wiringRequest(env, "POST", "/v1/legal/consents", `{}`, "", "")
	if rec.Code != 404 {
		t.Fatalf("switch off: POST /v1/legal/consents = %d body=%s, want 404", rec.Code, rec.Body.String())
	}
}

func seedPublicCMSFixtures(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO content_items (id,tenant_id,type,status,slot,priority,audience,schedule,current_version,created_by)
		VALUES ('c-real','t1','announcement',4,'home.test',100,'{}','{}'::jsonb,1,'ops'),
		       ('c-evil','evil','announcement',4,'home.test',100,'{}','{}'::jsonb,1,'ops');
		INSERT INTO content_versions (content_id,version,locale,payload,status)
		VALUES ('c-real',1,'en-US','{"blocks":[{"type":"text","value":"REAL-T1"}]}',4),
		       ('c-evil',1,'en-US','{"blocks":[{"type":"text","value":"EVIL-TENANT"}]}',4);
		INSERT INTO legal_documents (id,tenant_id,kind,locale,version,body_md,effective_at)
		VALUES ('doc-real','t1','terms','en-US','v1','T1-TERMS',now() - interval '1 hour'),
		       ('doc-evil','evil','terms','en-US','v1','EVIL-TERMS',now() - interval '1 hour');
		INSERT INTO media_assets (id,tenant_id,kind,mime,size_bytes,checksum,storage_key,status,uploaded_by)
		VALUES ('m-real','t1','image','image/png',1024,'chk-real','asset-1',2,'ops'),
		       ('m-evil','evil','image','image/png',1024,'chk-evil','evil-asset',2,'ops')`); err != nil {
		t.Fatalf("seed cms fixtures: %v", err)
	}
}

// TestCMSPublicRoutesMountedWithContextIdentity proves the opt-in wiring does
// three things together: it mounts the four user-facing routes on the gateway
// authenticated chain (no token -> 401), it resolves tenant/user from the
// session-derived api.Identity, and it ignores client-controlled query/body
// fields on every route including the append-only consent record.
func TestCMSPublicRoutesMountedWithContextIdentity(t *testing.T) {
	ctx := context.Background()
	cmsPool := wiringPool(t, "gwcmd_cms")
	resetWiringSchema(t, cmsPool, "gwcmd_cms")
	applyWiringMigration(t, cmsPool, "../../db/cms/migrations/001_init.sql")
	seedPublicCMSFixtures(t, cmsPool)

	t.Setenv("GATEWAY_CMS_PUBLIC_ENABLED", "true")
	t.Setenv("GATEWAY_CMS_SCHEMA", "gwcmd_cms")
	t.Setenv("CMS_SIGNING_KEY", "wiring-cms-signing-key")
	env := newWiringStack(t)

	// Mounted on the authenticated chain: a bare request is rejected before it
	// ever reaches a CMS handler.
	rec := wiringRequest(env, "GET", "/v1/content/home.test?locale=en-US", "", "", "")
	if rec.Code != 401 {
		t.Fatalf("mounted route without token = %d body=%s, want 401", rec.Code, rec.Body.String())
	}

	token, userID := wiringRegisterAndLogin(t, env, "cms_public_player")

	// Content delivery: query-param tenant/user impersonation is ignored.
	rec = wiringRequest(env, "GET", "/v1/content/home.test?tenant_id=evil&user_id=attacker&locale=en-US", "", token, "")
	if rec.Code != 200 {
		t.Fatalf("delivery = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "EVIL-TENANT") || !strings.Contains(body, "REAL-T1") {
		t.Fatalf("delivery did not use authenticated tenant: %s", body)
	}

	// Legal current: context tenant selects the doc, not ?tenant_id=evil.
	rec = wiringRequest(env, "GET", "/v1/legal/terms?tenant_id=evil&locale=en-US", "", token, "")
	if rec.Code != 200 {
		t.Fatalf("legal = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "EVIL-TERMS") || !strings.Contains(body, "T1-TERMS") {
		t.Fatalf("legal did not use authenticated tenant: %s", body)
	}

	// Consent is a compliance record: body identity is overwritten by context.
	consentBody := `{"tenant_id":"evil","user_id":"attacker","doc_id":"doc-real","version":"v1"}`
	rec = wiringRequest(env, "POST", "/v1/legal/consents", consentBody, token, "")
	if rec.Code != 201 {
		t.Fatalf("consent = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	var realConsent, evilConsent int
	if err := cmsPool.QueryRow(ctx, `SELECT count(*) FROM legal_consents WHERE tenant_id='t1' AND user_id=$1 AND doc_id='doc-real'`, userID).Scan(&realConsent); err != nil {
		t.Fatalf("count real consent: %v", err)
	}
	if err := cmsPool.QueryRow(ctx, `SELECT count(*) FROM legal_consents WHERE tenant_id='evil' AND user_id='attacker'`).Scan(&evilConsent); err != nil {
		t.Fatalf("count evil consent: %v", err)
	}
	if realConsent != 1 || evilConsent != 0 {
		t.Fatalf("consent identity: real=%d evil=%d, want 1/0", realConsent, evilConsent)
	}

	// Signed URL: mounted behind auth, usable with the injected signing key, and
	// (phase 6) only for a media asset owned by the authenticated tenant.
	rec = wiringRequest(env, "GET", "/v1/media/signed?key=asset-1", "", token, "")
	if rec.Code != 200 {
		t.Fatalf("signed url = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var signed struct {
		URL string `json:"url"`
	}
	wiringData(t, rec, &signed)
	if signed.URL == "" {
		t.Fatalf("signed url empty: %s", rec.Body.String())
	}

	// A key owned by another tenant is rejected; a spoofed ?tenant_id=evil must
	// not bypass the ownership check (context identity stays authoritative).
	rec = wiringRequest(env, "GET", "/v1/media/signed?key=evil-asset&tenant_id=evil", "", token, "")
	if rec.Code != 404 {
		t.Fatalf("cross-tenant signed url = %d body=%s, want 404", rec.Code, rec.Body.String())
	}

	// Impression: tenant/user come from context, not from the posted body.
	impBody := `{"tenant_id":"evil","user_id":"attacker","content_id":"c-real","action":"impression"}`
	rec = wiringRequest(env, "POST", "/v1/content/impressions", impBody, token, "")
	if rec.Code != 200 {
		t.Fatalf("impression = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var realImp, evilImp int
	if err := cmsPool.QueryRow(ctx, `SELECT count(*) FROM content_impressions WHERE tenant_id='t1' AND user_id=$1 AND content_id='c-real'`, userID).Scan(&realImp); err != nil {
		t.Fatalf("count real impression: %v", err)
	}
	if err := cmsPool.QueryRow(ctx, `SELECT count(*) FROM content_impressions WHERE tenant_id='evil' AND user_id='attacker'`).Scan(&evilImp); err != nil {
		t.Fatalf("count evil impression: %v", err)
	}
	if realImp != 1 || evilImp != 0 {
		t.Fatalf("impression identity: real=%d evil=%d, want 1/0", realImp, evilImp)
	}
}
