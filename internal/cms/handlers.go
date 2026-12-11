package cms

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
)

// RouteRegistrar mounts a single route. It mirrors notify.RouteRegistrar so a
// caller can place CMS routes behind an authentication chain. See roadmap §22:
// the user-facing routes must not be mounted on the public gateway until the
// identity model is reviewed; RegisterRoutesWith is the injection point for
// that future wiring and does not by itself expose anything publicly.
type RouteRegistrar func(method, pattern string, h http.HandlerFunc)

// RegisterRoutesWith mounts all CMS content/legal/media endpoints through
// register. Handlers resolve tenant/user via the store's optional public
// identity resolver when one is injected (see WithPublicIdentityResolver),
// otherwise they keep the legacy query-parameter behaviour.
func (s *Store) RegisterRoutesWith(register RouteRegistrar) {
	// W58 content & delivery
	register("POST", "/v1/admin/content", s.handleCreate)
	register("POST", "/v1/admin/content/{id}/submit", s.handleSubmit)
	register("POST", "/v1/admin/content/{id}/publish", s.handlePublish)
	register("POST", "/v1/admin/content/{id}/offline", s.handleOffline)
	register("POST", "/v1/admin/content/{id}/rollback", s.handleRollback)
	register("GET", "/v1/admin/content/{id}", s.handleGet)
	register("GET", "/v1/content/{slot}", s.handleDelivery)
	register("POST", "/v1/content/impressions", s.handleImpression)
	// W59 legal & media
	register("POST", "/v1/admin/legal", s.handleCreateLegal)
	register("GET", "/v1/admin/legal", s.handleListLegal)
	register("POST", "/v1/admin/legal/{id}/archive", s.handleArchiveLegal)
	register("POST", "/v1/admin/media", s.handleUploadMedia)
	register("POST", "/v1/admin/media/{id}/review", s.handleReviewMedia)
	register("POST", "/v1/admin/media/{id}/trash", s.handleTrashMedia)
	register("POST", "/v1/admin/media/{id}/restore", s.handleRestoreMedia)
	register("GET", "/v1/admin/media/reclaimable", s.handleReclaimable)
	register("GET", "/v1/legal/{kind}", s.handleCurrentLegal)
	register("POST", "/v1/legal/consents", s.handleConsent)
	register("GET", "/v1/media/signed", s.handleSignedURL)
}

// RegisterRoutes mounts all CMS endpoints on a bare mux. It is the existing
// entry point used by the admin mux and tests; gateway wiring should prefer
// RegisterRoutesWith so the routes can sit behind its authentication chain.
func (s *Store) RegisterRoutes(mux *http.ServeMux) {
	s.RegisterRoutesWith(func(method, pattern string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+pattern, h)
	})
}

// APIIdentityResolver is a ready-made PublicIdentityResolver backed by the
// gateway's api.Identity context. It requires a complete tenant+user pair and
// ignores query parameters, so a client cannot impersonate another tenant by
// setting ?tenant_id= / ?user_id= on the request.
func APIIdentityResolver(r *http.Request) (tenantID, userID string, ok bool) {
	id, present := api.IdentityFromContext(r.Context())
	if !present || id.TenantID == "" || id.UserID == "" {
		return "", "", false
	}
	return id.TenantID, id.UserID, true
}

// publicTenant resolves the tenant for a user-facing route. When a resolver is
// injected it is authoritative and query parameters are ignored; otherwise the
// legacy tenant_id query parameter is used.
func (s *Store) publicTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.publicIdentity != nil {
		tenant, _, ok := s.publicIdentity(r)
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, "AUTH_REQUIRED", "login required")
			return "", false
		}
		return tenant, true
	}
	tenant := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenant == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return "", false
	}
	return tenant, true
}

func (s *Store) actorAndTenant(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	actor, ok := admin.ActorFromContext(r.Context())
	if !ok || actor == "" {
		api.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "missing actor")
		return "", "", false
	}
	tenant := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenant == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return "", "", false
	}
	return actor, tenant, true
}

func (s *Store) handleCreate(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var in ContentInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	in.TenantID, in.CreatedBy = tenant, actor
	c, err := s.CreateContent(r.Context(), in)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, c)
}

func (s *Store) handleSubmit(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	c, err := s.SubmitForReview(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, c)
}

func (s *Store) handlePublish(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	c, err := s.Publish(r.Context(), tenant, r.PathValue("id"), actor)
	if s.writeErr(w, r, err) {
		return
	}
	s.InvalidateCache(tenant)
	api.WriteData(w, r, http.StatusOK, c)
}

func (s *Store) handleOffline(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	c, err := s.Offline(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	s.InvalidateCache(tenant)
	api.WriteData(w, r, http.StatusOK, c)
}

func (s *Store) handleRollback(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	c, err := s.Rollback(r.Context(), tenant, r.PathValue("id"), actor, body.Version)
	if s.writeErr(w, r, err) {
		return
	}
	s.InvalidateCache(tenant)
	api.WriteData(w, r, http.StatusOK, c)
}

func (s *Store) handleGet(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	c, err := s.GetContent(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, c)
}

func (s *Store) handleDelivery(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.publicTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	userID := q.Get("user_id")
	if s.publicIdentity != nil {
		// Resolver is authoritative: never let a query parameter impersonate
		// another user's targeting/snooze state.
		_, userID, _ = s.publicIdentity(r)
	}
	d := DeliveryContext{
		TenantID: tenant, UserID: userID, Locale: q.Get("locale"),
		Region: q.Get("region"), Channel: q.Get("channel"),
		Device: q.Get("device"), Platform: q.Get("platform"), AppVersion: q.Get("app_version"),
		VipLevel: atoi(q.Get("vip_level")),
	}
	items, err := s.DeliverCached(r.Context(), r.PathValue("slot"), d)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, items)
}

func (s *Store) handleImpression(w http.ResponseWriter, r *http.Request) {
	var ev ImpressionEvent
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	if s.publicIdentity != nil {
		tenant, user, ok := s.publicIdentity(r)
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, "AUTH_REQUIRED", "login required")
			return
		}
		ev.TenantID, ev.UserID = tenant, user
	}
	ok, err := s.RecordImpression(r.Context(), ev)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"recorded": ok})
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func (s *Store) handleCreateLegal(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var in LegalDocumentInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	in.TenantID = tenant
	doc, err := s.CreateLegalDocument(r.Context(), in)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, doc)
}

func (s *Store) handleListLegal(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	docs, err := s.ListLegalHistory(r.Context(), tenant, LegalKind(q.Get("kind")), q.Get("locale"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, docs)
}

func (s *Store) handleArchiveLegal(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	if err := s.ArchiveLegal(r.Context(), tenant, r.PathValue("id")); s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"archived": true})
}

func (s *Store) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	mime := r.Header.Get("Content-Type")
	data, err := io.ReadAll(io.LimitReader(r.Body, s.cfg.MediaMaxBytes+1))
	if err != nil || int64(len(data)) > s.cfg.MediaMaxBytes {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "CMS_MEDIA_SIZE", "payload too large")
		return
	}
	wD, _ := strconv.Atoi(r.URL.Query().Get("width"))
	hD, _ := strconv.Atoi(r.URL.Query().Get("height"))
	asset, err := s.UploadMedia(r.Context(), tenant, mime, data, actor, wD, hD)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, asset)
}

func (s *Store) handleReviewMedia(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		Approve bool `json:"approve"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	asset, err := s.ReviewMedia(r.Context(), tenant, r.PathValue("id"), body.Approve)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, asset)
}

func (s *Store) handleTrashMedia(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	asset, err := s.TrashMedia(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, asset)
}

func (s *Store) handleRestoreMedia(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	asset, err := s.RestoreMedia(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, asset)
}

func (s *Store) handleReclaimable(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	items, err := s.ListReclaimable(r.Context(), tenant, 0)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, items)
}

func (s *Store) handleCurrentLegal(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.publicTenant(w, r)
	if !ok {
		return
	}
	doc, err := s.CurrentLegal(r.Context(), tenant, LegalKind(r.PathValue("kind")), r.URL.Query().Get("locale"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, doc)
}

func (s *Store) handleConsent(w http.ResponseWriter, r *http.Request) {
	var in ConsentInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	if s.publicIdentity != nil {
		// Consent is a compliance record: tenant/user must come from the
		// authenticated context, never from client-supplied body fields.
		tenant, user, ok := s.publicIdentity(r)
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, "AUTH_REQUIRED", "login required")
			return
		}
		in.TenantID, in.UserID = tenant, user
	}
	id, err := s.RecordConsent(r.Context(), in)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{"id": id})
}

func (s *Store) handleSignedURL(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "key is required")
		return
	}
	if s.publicIdentity != nil {
		// Opt-in: when a trusted identity resolver is injected, the tenant comes
		// from the authenticated context and the storage key must belong to it.
		// Without a resolver the legacy behaviour below is unchanged. Use 404
		// (not 403) so a cross-tenant key never reveals whether the asset exists.
		tenant, ok := s.publicTenant(w, r)
		if !ok {
			return
		}
		owned, err := s.MediaOwnedByTenant(r.Context(), tenant, key)
		if s.writeErr(w, r, err) {
			return
		}
		if !owned {
			api.WriteError(w, r, http.StatusNotFound, "CMS_MEDIA_NOT_FOUND", "media not found")
			return
		}
	}
	ttl := 5 * time.Minute
	if raw := r.URL.Query().Get("ttl"); raw != "" {
		if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
			ttl = time.Duration(secs) * time.Second
		}
	}
	signed, err := s.SignMediaURL(key, ttl)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"url": signed})
}

func (s *Store) writeErr(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	var v *Violation
	if errors.As(err, &v) {
		status := v.HTTPStatus
		if status == 0 {
			status = http.StatusBadRequest
		}
		api.WriteError(w, r, status, v.Code, v.Detail)
		return true
	}
	api.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "operation failed")
	return true
}
