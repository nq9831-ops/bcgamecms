package cms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"bcgame/internal/api"
)

// These tests cover the §26 "放量前置①" fix: GET /v1/media/signed must not sign
// a storage_key that belongs to another tenant. The check is opt-in — it only
// runs when a trusted PublicIdentityResolver is injected — so the default
// (admin-gated) store keeps its pre-change behaviour with zero regression.

// seedMedia inserts a media_assets row directly so each test controls the
// tenant, storage_key and status precisely. The pool's search_path is already
// pinned to the test schema (see newTestEnv), matching the store's own queries.
func seedMedia(t *testing.T, s *Store, id, tenant, key string, status int16) {
	t.Helper()
	_, err := s.pool.Exec(context.Background(), `INSERT INTO media_assets
		(id,tenant_id,kind,mime,size_bytes,checksum,storage_key,status)
		VALUES ($1,$2,'image','image/png',1,'checksum',$3,$4)`, id, tenant, key, status)
	if err != nil {
		t.Fatalf("seed media %s: %v", id, err)
	}
}

// signedReq calls the handler directly. tenantClaim optionally spoofs the
// legacy ?tenant_id= query parameter; ident optionally supplies an
// authenticated api.Identity in the request context.
func signedReq(s *Store, key, tenantClaim string, ident *api.Identity) *httptest.ResponseRecorder {
	q := url.Values{}
	q.Set("key", key)
	if tenantClaim != "" {
		q.Set("tenant_id", tenantClaim)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/media/signed?"+q.Encode(), nil)
	if ident != nil {
		r = r.WithContext(api.WithIdentity(r.Context(), *ident))
	}
	w := httptest.NewRecorder()
	s.handleSignedURL(w, r)
	return w
}

func signedURLFrom(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode success body: %v (%s)", err, w.Body.String())
	}
	return env.Data.URL
}

func errorCodeFrom(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, w.Body.String())
	}
	return env.Code
}

func TestSignedURLResolverOwnTenantSucceeds(t *testing.T) {
	s, _ := w59Store(t)
	seedMedia(t, s, "media-real", "real", "real/cms-media/asset-real", 1)
	s.WithPublicIdentityResolver(APIIdentityResolver)
	ident := &api.Identity{TenantID: "real", UserID: "u1"}

	// Own key -> 200 and a verifiable signed URL.
	w := signedReq(s, "real/cms-media/asset-real", "", ident)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d want 200 body=%s", w.Code, w.Body.String())
	}
	signed := signedURLFrom(t, w)
	if signed == "" {
		t.Fatal("expected a signed url in response")
	}
	key, err := s.VerifyMediaURL(signed)
	if err != nil || key != "real/cms-media/asset-real" {
		t.Fatalf("verify signed url: key=%s err=%v", key, err)
	}

	// A spoofed ?tenant_id=evil must be ignored: the authenticated context
	// tenant "real" is authoritative, so a legitimate request still succeeds.
	w = signedReq(s, "real/cms-media/asset-real", "evil", ident)
	if w.Code != http.StatusOK {
		t.Fatalf("spoofed tenant_id broke own request: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestSignedURLResolverRejectsCrossTenantKey(t *testing.T) {
	s, _ := w59Store(t)
	seedMedia(t, s, "media-real", "real", "real/cms-media/asset-real", 1)
	seedMedia(t, s, "media-evil", "evil", "evil/cms-media/asset-evil", 1)
	s.WithPublicIdentityResolver(APIIdentityResolver)
	ident := &api.Identity{TenantID: "real", UserID: "u1"}

	// A key belonging to another tenant must be 404 (not 403), so its
	// existence is never disclosed.
	w := signedReq(s, "evil/cms-media/asset-evil", "", ident)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant status=%d want 404 body=%s", w.Code, w.Body.String())
	}
	if code := errorCodeFrom(t, w); code != "CMS_MEDIA_NOT_FOUND" {
		t.Fatalf("cross-tenant code=%s want CMS_MEDIA_NOT_FOUND", code)
	}

	// ?tenant_id=evil impersonation must not bypass: resolving as "evil" would
	// otherwise sign the evil asset. Context "real" stays authoritative -> 404.
	w = signedReq(s, "evil/cms-media/asset-evil", "evil", ident)
	if w.Code != http.StatusNotFound {
		t.Fatalf("tenant_id impersonation bypassed: status=%d body=%s", w.Code, w.Body.String())
	}
	if code := errorCodeFrom(t, w); code != "CMS_MEDIA_NOT_FOUND" {
		t.Fatalf("impersonation code=%s want CMS_MEDIA_NOT_FOUND", code)
	}

	// A storage key with no media_assets row (e.g. a thumbnail written by
	// files.Save) must not be signable either — the check is deliberately not
	// relaxed for thumbnails.
	w = signedReq(s, "real/cms-media-thumb/thumb-only", "", ident)
	if w.Code != http.StatusNotFound {
		t.Fatalf("rowless thumbnail key status=%d want 404 body=%s", w.Code, w.Body.String())
	}
}

func TestSignedURLResolverRejectsTrashedAsset(t *testing.T) {
	s, _ := w59Store(t)
	ctx := context.Background()
	seedMedia(t, s, "media-real", "real", "real/cms-media/asset-real", 1)
	asset, err := s.TrashMedia(ctx, "real", "media-real")
	if err != nil || asset.Status != 4 {
		t.Fatalf("trash: status=%d err=%v", asset.Status, err)
	}
	s.WithPublicIdentityResolver(APIIdentityResolver)
	ident := &api.Identity{TenantID: "real", UserID: "u1"}

	w := signedReq(s, "real/cms-media/asset-real", "", ident)
	if w.Code != http.StatusNotFound {
		t.Fatalf("trashed asset status=%d want 404 body=%s", w.Code, w.Body.String())
	}
	if code := errorCodeFrom(t, w); code != "CMS_MEDIA_NOT_FOUND" {
		t.Fatalf("trashed asset code=%s want CMS_MEDIA_NOT_FOUND", code)
	}
}

func TestSignedURLWithoutResolverKeepsLegacyBehaviour(t *testing.T) {
	s, _ := w59Store(t)
	// No resolver injected: the endpoint signs any key with no ownership
	// lookup, exactly as before the change (admin mux keeps zero regression).
	cases := []struct {
		key   string
		ident *api.Identity
	}{
		{"anything/cms-media/no-such-row", nil},
		// Even a present identity context must not trigger the ownership
		// check unless a resolver was explicitly injected.
		{"someone-else/cms-media/foreign", &api.Identity{TenantID: "real", UserID: "u1"}},
	}
	for _, c := range cases {
		w := signedReq(s, c.key, "", c.ident)
		if w.Code != http.StatusOK {
			t.Fatalf("legacy status=%d want 200 for %q body=%s", w.Code, c.key, w.Body.String())
		}
		got, err := s.VerifyMediaURL(signedURLFrom(t, w))
		if err != nil || got != c.key {
			t.Fatalf("legacy verify key=%s err=%v (want %q)", got, err, c.key)
		}
	}
}

func TestSignedURLResolverMissingIdentityIsUnauthorized(t *testing.T) {
	s, _ := w59Store(t)
	seedMedia(t, s, "media-real", "real", "real/cms-media/asset-real", 1)
	s.WithPublicIdentityResolver(APIIdentityResolver)

	// Resolver injected but no api.Identity in context: even a tenant_id query
	// must not be accepted.
	w := signedReq(s, "real/cms-media/asset-real", "real", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401 body=%s", w.Code, w.Body.String())
	}
	if code := errorCodeFrom(t, w); code != "AUTH_REQUIRED" {
		t.Fatalf("code=%s want AUTH_REQUIRED", code)
	}
}

// TestMediaOwnedByTenantStatusAndScope pins the query semantics directly:
// pending/approved are eligible, rejected/trashed are not, and a missing row
// is (false, nil) rather than an error. Wrong-tenant keys never match.
func TestMediaOwnedByTenantStatusAndScope(t *testing.T) {
	s, _ := w59Store(t)
	ctx := context.Background()
	seedMedia(t, s, "m-pending", "real", "real/cms-media/pending", 1)
	seedMedia(t, s, "m-approved", "real", "real/cms-media/approved", 2)
	seedMedia(t, s, "m-rejected", "real", "real/cms-media/rejected", 3)
	seedMedia(t, s, "m-trashed", "real", "real/cms-media/trashed", 4)
	seedMedia(t, s, "m-evil", "evil", "evil/cms-media/only-evil", 1)

	cases := []struct {
		tenant, key string
		want        bool
	}{
		{"real", "real/cms-media/pending", true},
		{"real", "real/cms-media/approved", true},
		{"real", "real/cms-media/rejected", false},
		{"real", "real/cms-media/trashed", false},
		{"real", "evil/cms-media/only-evil", false}, // wrong tenant
		{"evil", "real/cms-media/pending", false},   // wrong tenant
		{"real", "real/cms-media/missing", false},   // no row -> false, nil
	}
	for _, c := range cases {
		got, err := s.MediaOwnedByTenant(ctx, c.tenant, c.key)
		if err != nil {
			t.Fatalf("MediaOwnedByTenant(%q,%q) err=%v", c.tenant, c.key, err)
		}
		if got != c.want {
			t.Fatalf("MediaOwnedByTenant(%q,%q)=%v want %v", c.tenant, c.key, got, c.want)
		}
	}
}
