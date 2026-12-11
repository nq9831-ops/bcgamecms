package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"bcgame/internal/api"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

const maxAuthorizationBodyBytes = 2 << 20

var (
	errKYCRecordNotFound = errors.New("admin: kyc record not found")
	errConflictingTenant = errors.New("admin: conflicting tenant selectors")
	errTenantDatabase    = errors.New("admin: tenant lookup database failure")
)

type authorizedTenantContextKey struct{}

// EffectiveTenantID returns the tenant resolved and authorized by the admin
// middleware. It is empty for bootstrap handlers and global routes without an
// explicit tenant.
func EffectiveTenantID(r *http.Request) string {
	tenantID, _ := r.Context().Value(authorizedTenantContextKey{}).(string)
	return tenantID
}

func setAuthorizedTenant(r *http.Request, tenantID string) {
	if tenantID == "" {
		return
	}
	*r = *r.WithContext(context.WithValue(r.Context(), authorizedTenantContextKey{}, tenantID))
}

func authorizedRequestTenant(r *http.Request) string {
	if tenantID := EffectiveTenantID(r); tenantID != "" {
		return tenantID
	}
	return strings.TrimSpace(r.URL.Query().Get("tenant_id"))
}

// Authorize requires an enabled database-backed actor to hold permission in the
// request tenant. An empty AdminSchema and actors without a database account are
// bootstrap superadmins.
func (s *Store) Authorize(permission string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.adminSchema == "" {
				next.ServeHTTP(w, r)
				return
			}
			exists, enabled, err := s.adminAccount(r.Context(), adminActor(r))
			if err != nil {
				writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
				return
			}
			if exists && !enabled {
				writeAdminError(w, r, http.StatusForbidden, "FORBIDDEN", "permission denied")
				return
			}
			tenantID, err := s.requestTenantID(w, r)
			if err != nil {
				s.writeTenantError(w, r, err)
				return
			}
			if tenantID == "" {
				writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
				return
			}
			allowed, err := s.hasPermission(r.Context(), adminActor(r), tenantID, permission)
			if err != nil {
				writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
				return
			}
			if !allowed {
				writeAdminError(w, r, http.StatusForbidden, "FORBIDDEN", "permission denied")
				return
			}
			setAuthorizedTenant(r, tenantID)
			next.ServeHTTP(w, r)
		})
	}
}

// authorizeRoutes applies the design's method-and-path permission matrix before
// ServeMux dispatch. Unknown routes remain available only to bootstrap actors.
func (s *Store) authorizeRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.adminSchema == "" {
			next.ServeHTTP(w, r)
			return
		}
		exists, enabled, err := s.adminAccount(r.Context(), adminActor(r))
		if err != nil {
			writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
			return
		}
		if exists && !enabled {
			writeAdminError(w, r, http.StatusForbidden, "FORBIDDEN", "permission denied")
			return
		}
		permission := routePermission(r)
		if permission == "" {
			exists, _, err := s.adminAccount(r.Context(), adminActor(r))
			if err != nil {
				writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
				return
			}
			if !exists && s.bootstrapActor != "" && adminActor(r) == s.bootstrapActor {
				next.ServeHTTP(w, r)
				return
			}
			writeAdminError(w, r, http.StatusForbidden, "FORBIDDEN", "permission denied")
			return
		}

		tenantID, err := s.requestTenantID(w, r)
		if err != nil {
			s.writeTenantError(w, r, err)
			return
		}
		if !globalPermissionRoute(r) && tenantID == "" {
			writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
			return
		}
		allowed, err := s.hasPermission(r.Context(), adminActor(r), tenantID, permission)
		if err != nil {
			writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
			return
		}
		// W0 merge: accept the migrated operations code as an alternative on
		// routes whose primary code is retained for backwards compatibility.
		// A role with the legacy code keeps access; a role holding only the new
		// code is admitted too.
		if !allowed {
			for _, alternate := range OpsPermissionAlternates(r) {
				allowed, err = s.hasPermission(r.Context(), adminActor(r), tenantID, alternate)
				if err != nil {
					writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize request")
					return
				}
				if allowed {
					break
				}
			}
		}
		if !allowed {
			writeAdminError(w, r, http.StatusForbidden, "FORBIDDEN", "permission denied")
			return
		}
		setAuthorizedTenant(r, tenantID)
		next.ServeHTTP(w, r)
	})
}

func (s *Store) writeTenantError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errKYCRecordNotFound) {
		writeAdminError(w, r, http.StatusNotFound, "KYC_NOT_FOUND", "kyc record not found")
		return
	}
	if errors.Is(err, errTenantDatabase) {
		writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resolve request tenant")
		return
	}
	writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid tenant_id request")
}

// requestTenantID resolves query, JSON, multipart, then KYC record ownership.
// Any body consumed here is restored for both downstream handlers and audit.
func (s *Store) requestTenantID(w http.ResponseWriter, r *http.Request) (string, error) {
	tenantID, err := s.explicitRequestTenantID(w, r)
	if err != nil {
		return "", err
	}
	if tenantID != "" {
		return tenantID, nil
	}
	return s.kycRecordTenant(r)
}

func (s *Store) explicitRequestTenantID(w http.ResponseWriter, r *http.Request) (string, error) {
	queryTenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if r.Body == nil {
		return queryTenantID, nil
	}
	mediaType, mediaParams, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	isJSON := mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
	isMultipart := mediaType == "multipart/form-data"
	if !isJSON && !isMultipart {
		return queryTenantID, nil
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthorizationBodyBytes))
	r.Body = io.NopCloser(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return queryTenantID, nil
	}
	var bodyTenantID string
	if isJSON {
		var request struct {
			TenantID string `json:"tenant_id"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			return "", fmt.Errorf("admin: decode tenant_id: %w", err)
		}
		bodyTenantID = strings.TrimSpace(request.TenantID)
	} else {
		form, err := multipart.NewReader(bytes.NewReader(data), mediaParams["boundary"]).ReadForm(maxAuthorizationBodyBytes)
		if err != nil {
			return "", fmt.Errorf("admin: parse tenant form: %w", err)
		}
		r.MultipartForm = form
		r.Form = form.Value
		if values := form.Value["tenant_id"]; len(values) > 0 {
			bodyTenantID = strings.TrimSpace(values[0])
		}
	}
	if queryTenantID != "" && bodyTenantID != "" && queryTenantID != bodyTenantID {
		return "", errors.New("admin: tenant_id mismatch")
	}
	if bodyTenantID != "" {
		return bodyTenantID, nil
	}
	return queryTenantID, nil
}

func (s *Store) kycRecordTenant(r *http.Request) (string, error) {
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segments) < 4 || segments[0] != "v1" || segments[1] != "admin" || segments[2] != "kyc" {
		return "", nil
	}
	if segments[3] == "" {
		return "", nil
	}
	if r.Method == http.MethodGet && len(segments) != 6 {
		return "", nil
	}
	if r.Method != http.MethodGet && (len(segments) != 5 || segments[4] != "approve" && segments[4] != "reject") {
		return "", nil
	}
	var tenantID string
	err := s.pool.QueryRow(r.Context(), `SELECT tenant_id FROM `+s.authSchema+`.kyc_records WHERE id=$1`, segments[3]).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errKYCRecordNotFound
	}
	if err != nil {
		return "", fmt.Errorf("%w: get kyc tenant: %w", errTenantDatabase, err)
	}
	return tenantID, nil
}

// hasPermission returns true for bootstrap actors, false for disabled actors,
// and otherwise checks a permission in the requested tenant (or any tenant for
// global routes). An empty permission only checks whether the actor is enabled.
func (s *Store) hasPermission(ctx context.Context, actor, tenantID, permission string) (bool, error) {
	exists, enabled, err := s.adminAccount(ctx, actor)
	if err != nil {
		return false, err
	}
	if !exists {
		return s.bootstrapActor != "" && actor == s.bootstrapActor, nil
	}
	if !enabled || permission == "" {
		return enabled, nil
	}
	var allowed bool
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1
		FROM `+s.table("admin_users")+` u
		JOIN `+s.table("admin_user_roles")+` ur ON ur.admin_user_id = u.id
		JOIN `+s.table("role_permissions")+` rp
			ON rp.role_id = ur.role_id AND rp.tenant_id = ur.tenant_id
		WHERE u.username = $1
			AND ($2 = '' OR ur.tenant_id = $2)
			AND rp.permission_code = $3
	)`, actor, tenantID, permission).Scan(&allowed)
	if err != nil {
		return false, fmt.Errorf("admin: check permission: %w", err)
	}
	return allowed, nil
}

func (s *Store) adminAccount(ctx context.Context, actor string) (exists, enabled bool, err error) {
	var status int16
	err = s.pool.QueryRow(ctx, `SELECT status FROM `+s.table("admin_users")+` WHERE username=$1`, actor).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("admin: get account status: %w", err)
	}
	return true, status != 2, nil
}

// routePermission maps concrete admin routes to the exact permission dictionary.
func routePermission(r *http.Request) string {
	segments := adminRouteSegments(r.URL.EscapedPath())
	if len(segments) < 1 {
		return ""
	}
	resource := segments[0]
	method := r.Method
	switch resource {
	case "deposits", "bets", "users":
		if method == http.MethodGet && len(segments) == 1 {
			return "reports.view"
		}
		// W55-W57 BOB operator routes (the bare GET /bets above keeps its
		// legacy reports.view primary and bob.view alternate).
		if resource == "bets" {
			if method == http.MethodGet && len(segments) == 2 && segments[1] == "search" {
				return "bob.view"
			}
			if method == http.MethodGet && len(segments) == 3 && segments[2] == "snapshot" {
				return "bob.view"
			}
			if method == http.MethodPost && len(segments) == 2 && (segments[1] == "supplement" || segments[1] == "batch-cancel") {
				return "bob.operate"
			}
			if method == http.MethodPost && len(segments) == 3 && segments[1] != "" &&
				(segments[2] == "cancel" || segments[2] == "void" || segments[2] == "recalc") {
				return "bob.operate"
			}
		}
	case "bet-exceptions":
		if method == http.MethodGet && len(segments) == 1 {
			return "bob.view"
		}
		if method == http.MethodPost && (len(segments) == 1 ||
			len(segments) == 3 && segments[1] != "" && (segments[2] == "claim" || segments[2] == "resolve") ||
			len(segments) == 2 && segments[1] == "batch-resolve") {
			return "bob.operate"
		}
	case "bet-search-history":
		if method == http.MethodGet && len(segments) == 1 {
			return "bob.view"
		}
	case "bet-adjustments":
		if method == http.MethodGet {
			return "bob.view"
		}
	case "bet-adjustment-stats":
		if method == http.MethodGet && len(segments) == 1 {
			return "bob.view"
		}
	case "bet-recalc-batches":
		if method == http.MethodPost {
			return "bob.operate"
		}
	case "games":
		if method == http.MethodGet && len(segments) == 1 {
			return "games.view"
		}
		if method == http.MethodPatch && len(segments) == 3 && segments[1] != "" && (segments[2] == "display" || segments[2] == "accepting") {
			return "games.manage"
		}
	case "draws":
		if method == http.MethodGet && (len(segments) == 1 || len(segments) == 2 && segments[1] != "") {
			return "reports.view"
		}
		if method == http.MethodPost && len(segments) == 3 && segments[1] != "" && segments[2] == "vault-preview" {
			return "reports.view"
		}
	case "diffs":
		if method == http.MethodGet && len(segments) == 1 {
			return "diffs.view"
		}
		if method == http.MethodPost && len(segments) == 3 && segments[1] != "" {
			switch segments[2] {
			case "request-credit":
				return "diffs.request_credit"
			case "approve-credit":
				return "diffs.approve_credit"
			case "reject":
				return "diffs.reject"
			case "close":
				return "diffs.close"
			}
		}
	case "withdrawals":
		if method == http.MethodGet && len(segments) == 1 {
			return "withdrawals.view"
		}
		if len(segments) == 3 && segments[1] != "" {
			if method == http.MethodGet && segments[2] == "payout" {
				return "withdrawals.view"
			}
			if method == http.MethodPost {
				switch segments[2] {
				case "approve":
					return "withdrawals.approve"
				case "reject":
					return "withdrawals.reject"
				case "payout":
					return "withdrawals.payout"
				}
			}
		}
	case "payees":
		if method == http.MethodGet && len(segments) == 2 && segments[1] == "verifications" {
			return "payees.view"
		}
		if method == http.MethodPost && len(segments) == 3 && segments[1] != "" && segments[2] == "review" {
			return "payees.review"
		}
	case "kyc":
		if method == http.MethodGet && len(segments) == 1 {
			return "kyc.view"
		}
		if len(segments) >= 3 && segments[1] != "" {
			if method == http.MethodGet && len(segments) == 4 && segments[2] == "files" && segments[3] != "" {
				return "kyc.files"
			}
			if method == http.MethodPost && len(segments) == 3 && (segments[2] == "approve" || segments[2] == "reject") {
				return "kyc.review"
			}
		}
	case "risk":
		if len(segments) >= 2 && segments[1] == "rules" {
			if method == http.MethodGet && len(segments) == 2 {
				return "risk.rules.view"
			}
			if len(segments) == 2 && method == http.MethodPost || len(segments) == 3 && segments[2] != "" && (method == http.MethodPatch || method == http.MethodDelete) {
				return "risk.rules.manage"
			}
		}
	case "rg":
		if method == http.MethodGet && len(segments) == 3 && segments[1] == "users" && segments[2] != "" {
			return "rg.view"
		}
		if method == http.MethodPost && len(segments) == 4 && segments[1] == "users" && segments[2] != "" {
			switch segments[3] {
			case "limits", "cooling-off":
				return "rg.manage"
			}
		}
	case "rbac":
		if len(segments) >= 2 {
			if method == http.MethodGet && len(segments) == 2 && (segments[1] == "users" || segments[1] == "roles" || segments[1] == "permissions") {
				return "rbac.view"
			}
			if method == http.MethodPost && len(segments) == 4 && segments[1] == "users" && segments[2] != "" && segments[3] == "roles" {
				return "rbac.manage"
			}
			if method == http.MethodDelete && len(segments) == 5 && segments[1] == "users" && segments[2] != "" && segments[3] == "roles" && segments[4] != "" {
				return "rbac.manage"
			}
		}
	case "reports":
		// W64 nine reports, drill-down, quality, agent summary and export.
		// The bare daily route keeps its legacy reports.view code.
		if method == http.MethodGet {
			return "reports.view"
		}
		if method == http.MethodPost && len(segments) >= 2 && segments[len(segments)-1] == "export" {
			return "reports.export"
		}
	case "data-quality":
		if method == http.MethodGet {
			return "reports.view"
		}
	case "agent":
		// W64 agent report summary: /v1/agent/reports/summary. Read-only and
		// scoped by the agent line/region carried in the server-built W64Scope.
		if method == http.MethodGet && len(segments) >= 2 && segments[1] == "reports" {
			return "reports.view"
		}
	case "export-jobs":
		// W64 export-jobs listing uses the export.view code seeded by
		// migration 008; 007's export.approve remains for approval actions.
		if method == http.MethodGet {
			return "export.view"
		}
	case "disputes":
		// W62 CS dispute evidence chain. Reads are view-level; any operator
		// action (accept/evidence/decision/escalate/execute/notify/appeal)
		// requires the dispute code; reviews require supervisor.
		if method == http.MethodGet {
			return "cs.view"
		}
		if method == http.MethodPost && len(segments) >= 3 && segments[len(segments)-1] == "review" {
			return "cs.supervise"
		}
		if method == http.MethodPost {
			return "cs.dispute"
		}
	case "metrics":
		if method == http.MethodGet && len(segments) == 1 {
			return "reports.view"
		}
	case "recon":
		if len(segments) >= 2 {
			if method == http.MethodGet && len(segments) == 2 && (segments[1] == "entries" || segments[1] == "integrity") {
				return "reports.view"
			}
			if method == http.MethodPost && len(segments) == 3 && segments[1] == "batches" && segments[2] == "import" {
				return "reports.manage"
			}
			if method == http.MethodPost && len(segments) == 4 && segments[2] != "" && (segments[1] == "entries" || segments[1] == "integrity") && segments[3] == "close" {
				return "reports.manage"
			}
		}
	case "tickets":
		if method == http.MethodGet && (len(segments) == 1 || len(segments) == 2 && segments[1] != "") {
			return "tickets.view"
		}
		if method == http.MethodPost && len(segments) == 1 || method == http.MethodPatch && len(segments) == 2 && segments[1] != "" {
			return "tickets.manage"
		}
		if method == http.MethodPost && len(segments) == 3 && segments[1] != "" && segments[2] == "messages" {
			return "tickets.manage"
		}
	case "content":
		if method == http.MethodGet {
			return "cms.view"
		}
		if method == http.MethodPost {
			// Publishing requires the dedicated review code; everything else
			// (create/submit/offline/rollback) is manage.
			if len(segments) == 3 && segments[1] != "" && segments[2] == "publish" {
				return "cms.review"
			}
			return "cms.manage"
		}
	case "legal":
		if method == http.MethodGet {
			return "cms.view"
		}
		if method == http.MethodPost {
			return "cms.manage"
		}
	case "media":
		if method == http.MethodGet {
			return "cms.view"
		}
		if method == http.MethodPost {
			return "cms.manage"
		}
	}
	return ""
}

func adminPathSegments(path string) []string {
	if !strings.HasPrefix(path, "/") {
		return nil
	}
	escaped := strings.Split(path, "/")
	segments := make([]string, len(escaped))
	for i, segment := range escaped {
		decoded, err := url.PathUnescape(segment)
		if err != nil || strings.Contains(decoded, "/") {
			return nil
		}
		segments[i] = decoded
	}
	return segments[1:]
}

func globalPermissionRoute(r *http.Request) bool {
	segments := adminRouteSegments(r.URL.EscapedPath())
	if r.Method != http.MethodGet {
		return false
	}
	return len(segments) == 1 && segments[0] == "metrics" ||
		len(segments) == 2 && segments[0] == "rbac" && segments[1] == "permissions"
}

func adminRouteSegments(path string) []string {
	segments := adminPathSegments(path)
	if len(segments) < 2 || segments[0] != "v1" || segments[1] != "admin" {
		return nil
	}
	return segments[2:]
}

func writeAdminError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	requestID := api.RequestIDFromContext(r.Context())
	if requestID == "" {
		requestID = ulid.Make().String()
	}
	w.Header().Set(api.RequestIDHeader, requestID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(adminErrorResponse{
		Error: adminError{Code: code, Message: message}, RequestID: requestID,
	})
}
