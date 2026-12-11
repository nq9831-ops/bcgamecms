package cms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bcgame/internal/api"
)

// TestPublicIdentityOptInVerified covers roadmap §22's injection point: the
// user-facing CMS routes can resolve tenant/user from an authenticated context,
// and client-controlled query/body fields cannot impersonate another identity.
// The resolver is opt-in, so deployments that do not inject one are unchanged.

func TestPublicIdentityResolverContextOverridesQuery(t *testing.T) {
	s, rev, _ := cmsStore(t)
	rev.approved = true
	ctx := context.Background()

	// Seed one published banner for tenant "real" and one for tenant "evil".
	seed := func(tenant, slot, text string) {
		c, err := s.CreateContent(ctx, ContentInput{
			TenantID: tenant, Type: TypeAnnouncement, Slot: slot, CreatedBy: "ops", Priority: 100,
			Locales: map[string]json.RawMessage{"en-US": payload(`[{"type":"text","value":"` + text + `"}]`)},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.SubmitForReview(ctx, tenant, c.ID)
		if _, err := s.Publish(ctx, tenant, c.ID, "ops"); err != nil {
			t.Fatal(err)
		}
	}
	seed("real", "home.pitest", "REAL")
	seed("evil", "home.pitest", "EVIL")

	// Inject a resolver backed by the api.Identity context.
	s.WithPublicIdentityResolver(APIIdentityResolver)

	// The request claims tenant=evil via query, but the authenticated context
	// is tenant=real. The resolver must win.
	r := httptest.NewRequest(http.MethodGet, "/v1/content/home.pitest?tenant_id=evil&user_id=attacker&locale=en-US", nil)
	r = r.WithContext(api.WithIdentity(r.Context(), api.Identity{TenantID: "real", UserID: "u1"}))
	r.SetPathValue("slot", "home.pitest")
	w := httptest.NewRecorder()
	s.handleDelivery(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("delivery status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "EVIL") || !strings.Contains(body, "REAL") {
		t.Fatalf("tenant impersonation not prevented: %s", body)
	}
}

func TestPublicIdentityResolverMissingContextIsUnauthorized(t *testing.T) {
	s, _, _ := cmsStore(t)
	s.WithPublicIdentityResolver(APIIdentityResolver)

	// No identity in context: even a query-param tenant must not be accepted
	// once the resolver is injected.
	r := httptest.NewRequest(http.MethodGet, "/v1/content/home.legal?tenant_id=real", nil)
	r.SetPathValue("slot", "home.legal")
	w := httptest.NewRecorder()
	s.handleDelivery(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401 body=%s", w.Code, w.Body.String())
	}
}

func TestPublicIdentityResolverConsentUsesContext(t *testing.T) {
	s, _ := w59Store(t)
	ctx := context.Background()
	doc, err := s.CreateLegalDocument(ctx, LegalDocumentInput{
		TenantID: "real", Kind: LegalTerms, Locale: "en-US", Version: "v1",
		BodyMD: "terms", EffectiveAt: time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	s.WithPublicIdentityResolver(APIIdentityResolver)

	// Body claims tenant=evil/user=attacker; context is real/u1.
	body := `{"tenant_id":"evil","user_id":"attacker","doc_id":"` + doc.ID + `","version":"v1"}`
	r := httptest.NewRequest(http.MethodPost, "/v1/legal/consents", strings.NewReader(body))
	r = r.WithContext(api.WithIdentity(r.Context(), api.Identity{TenantID: "real", UserID: "u1"}))
	w := httptest.NewRecorder()
	s.handleConsent(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("consent status=%d body=%s", w.Code, w.Body.String())
	}
	ok, err := s.HasConsent(ctx, "real", "u1", doc.ID, "v1")
	if err != nil || !ok {
		t.Fatalf("consent recorded for context identity: ok=%v err=%v", ok, err)
	}
	okEvil, _ := s.HasConsent(ctx, "evil", "attacker", doc.ID, "v1")
	if okEvil {
		t.Fatal("consent leaked to impersonated body identity")
	}
}

func TestLegacyQueryParamsUnchangedWithoutResolver(t *testing.T) {
	s, rev, _ := cmsStore(t)
	rev.approved = true
	ctx := context.Background()
	c, err := s.CreateContent(ctx, ContentInput{
		TenantID: "legacy", Type: TypeAnnouncement, Slot: "home.legal", CreatedBy: "ops", Priority: 100,
		Locales: map[string]json.RawMessage{"en-US": payload(`[{"type":"text","value":"LEGACY"}]`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.SubmitForReview(ctx, "legacy", c.ID)
	if _, err := s.Publish(ctx, "legacy", c.ID, "ops"); err != nil {
		t.Fatal(err)
	}

	// No resolver injected: legacy query-param behaviour must be intact.
	r := httptest.NewRequest(http.MethodGet, "/v1/content/home.legal?tenant_id=legacy&locale=en-US", nil)
	r.SetPathValue("slot", "home.legal")
	w := httptest.NewRecorder()
	s.handleDelivery(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "LEGACY") {
		t.Fatalf("legacy behaviour broken: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRegisterRoutesWithMountsAllRoutes(t *testing.T) {
	s, _, _ := cmsStore(t)
	var got []string
	s.RegisterRoutesWith(func(method, pattern string, _ http.HandlerFunc) {
		got = append(got, method+" "+pattern)
	})
	want := map[string]bool{
		"GET /v1/content/{slot}":  false,
		"GET /v1/legal/{kind}":    false,
		"POST /v1/legal/consents": false,
		"GET /v1/media/signed":    false,
	}
	for _, r := range got {
		if _, ok := want[r]; ok {
			want[r] = true
		}
	}
	for r, seen := range want {
		if !seen {
			t.Fatalf("route %s not registered via RegisterRoutesWith", r)
		}
	}
}
