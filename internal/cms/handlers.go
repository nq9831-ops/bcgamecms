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

// RegisterRoutes mounts all CMS content/legal/media endpoints on the admin mux.
func (s *Store) RegisterRoutes(mux *http.ServeMux) {
	// W58 content & delivery
	mux.HandleFunc("POST /v1/admin/content", s.handleCreate)
	mux.HandleFunc("POST /v1/admin/content/{id}/submit", s.handleSubmit)
	mux.HandleFunc("POST /v1/admin/content/{id}/publish", s.handlePublish)
	mux.HandleFunc("POST /v1/admin/content/{id}/offline", s.handleOffline)
	mux.HandleFunc("POST /v1/admin/content/{id}/rollback", s.handleRollback)
	mux.HandleFunc("GET /v1/admin/content/{id}", s.handleGet)
	mux.HandleFunc("GET /v1/content/{slot}", s.handleDelivery)
	mux.HandleFunc("POST /v1/content/impressions", s.handleImpression)
	// W59 legal & media
	mux.HandleFunc("POST /v1/admin/legal", s.handleCreateLegal)
	mux.HandleFunc("GET /v1/admin/legal", s.handleListLegal)
	mux.HandleFunc("POST /v1/admin/legal/{id}/archive", s.handleArchiveLegal)
	mux.HandleFunc("POST /v1/admin/media", s.handleUploadMedia)
	mux.HandleFunc("POST /v1/admin/media/{id}/review", s.handleReviewMedia)
	mux.HandleFunc("POST /v1/admin/media/{id}/trash", s.handleTrashMedia)
	mux.HandleFunc("POST /v1/admin/media/{id}/restore", s.handleRestoreMedia)
	mux.HandleFunc("GET /v1/admin/media/reclaimable", s.handleReclaimable)
	mux.HandleFunc("GET /v1/legal/{kind}", s.handleCurrentLegal)
	mux.HandleFunc("POST /v1/legal/consents", s.handleConsent)
	mux.HandleFunc("GET /v1/media/signed", s.handleSignedURL)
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
	tenant := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenant == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	q := r.URL.Query()
	d := DeliveryContext{
		TenantID: tenant, UserID: q.Get("user_id"), Locale: q.Get("locale"),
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
	tenant := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenant == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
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
