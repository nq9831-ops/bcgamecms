package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

var adminPermissions = []string{
	"diffs.read", "diffs.write", "withdrawals.read", "withdrawals.write",
	"kyc.read", "kyc.write", "risk.read", "risk.write", "rbac.read", "rbac.write",
	"reports.read", "reports.write", "tickets.read", "tickets.write",
}

var (
	ErrRBACNotFound = errors.New("admin: rbac subject not found")
	ErrRBACInvalid  = errors.New("admin: invalid rbac request")
)

type authorizationPrincipal struct {
	actor     string
	bootstrap bool
}

type principalContextKey struct{}

// Authorize enforces a fine-grained permission for database accounts. The
// literal superadmin bootstrap token bypasses database role lookups.
func (s *Store) Authorize(permission string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, ok := r.Context().Value(principalContextKey{}).(authorizationPrincipal)
			if !ok || principal.actor == "" {
				unauthorized(w)
				return
			}
			allowed := principal.bootstrap
			if !allowed && knownAdminPermission(permission) {
				var err error
				allowed, err = s.hasPermission(r.Context(), principal.actor, permission, requestTenantID(r))
				if err != nil {
					writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "authorization failed")
					return
				}
			}
			if !allowed {
				writeKYCError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permission")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func knownAdminPermission(permission string) bool {
	for _, candidate := range adminPermissions {
		if candidate == permission {
			return true
		}
	}
	return false
}

func (s *Store) hasPermission(ctx context.Context, actor, permission, tenantID string) (bool, error) {
	query := `
		SELECT EXISTS (
			SELECT 1 FROM ` + s.adminSchema + `.admin_users u
			JOIN ` + s.adminSchema + `.admin_user_roles ur ON ur.user_id = u.id
			JOIN ` + s.adminSchema + `.roles r ON r.id = ur.role_id
			JOIN ` + s.adminSchema + `.role_permissions rp ON rp.role_id = r.id
			WHERE u.username = $1 AND u.status = 1 AND rp.permission_code = $2
			  AND ($3 = '' OR r.tenant_id = $3)
		)`
	var allowed bool
	if err := s.pool.QueryRow(ctx, query, actor, permission, tenantID).Scan(&allowed); err != nil {
		return false, fmt.Errorf("admin: authorize: %w", err)
	}
	return allowed, nil
}

func requestTenantID(r *http.Request) string {
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id")); tenantID != "" {
		return tenantID
	}
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || len(body) > 64<<10 {
		return ""
	}
	var payload struct {
		TenantID string `json:"tenant_id"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.TenantID)
}

func routePermission(method, path string) string {
	write := method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
	resource, permission := "", ""
	switch {
	case strings.HasPrefix(path, "/v1/admin/diffs"):
		resource, permission = "diffs", "diffs"
	case strings.HasPrefix(path, "/v1/admin/deposits"):
		resource, permission = "reports", "reports"
	case strings.HasPrefix(path, "/v1/admin/withdrawals"):
		resource, permission = "withdrawals", "withdrawals"
	case strings.HasPrefix(path, "/v1/admin/bets"):
		resource, permission = "reports", "reports"
	case strings.HasPrefix(path, "/v1/admin/users"):
		resource, permission = "rbac", "rbac"
	case strings.HasPrefix(path, "/v1/admin/kyc"):
		resource, permission = "kyc", "kyc"
	case strings.HasPrefix(path, "/v1/admin/risk/"):
		resource, permission = "risk", "risk"
	case strings.HasPrefix(path, "/v1/admin/rbac"):
		resource, permission = "rbac", "rbac"
	case strings.HasPrefix(path, "/v1/admin/reports/"), strings.HasPrefix(path, "/v1/admin/metrics"), strings.HasPrefix(path, "/v1/admin/recon/"):
		resource, permission = "reports", "reports"
	case strings.HasPrefix(path, "/v1/admin/tickets"):
		resource, permission = "tickets", "tickets"
	default:
		return ""
	}
	if write {
		return permission + ".write"
	}
	return resource + ".read"
}

func (s *Store) authorizeRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		permission := routePermission(r.Method, r.URL.Path)
		if permission == "" {
			if principal, ok := r.Context().Value(principalContextKey{}).(authorizationPrincipal); ok && principal.bootstrap {
				next.ServeHTTP(w, r)
				return
			}
			writeKYCError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permission")
			return
		}
		s.Authorize(permission)(next).ServeHTTP(w, r)
	})
}

// AdminUser is an RBAC account; authentication secrets are never selected.
type AdminUser struct {
	ID       int64    `json:"id"`
	Username string   `json:"username"`
	Status   int16    `json:"status"`
	Roles    []string `json:"roles"`
}

// Role is a tenant-scoped role and its permission codes.
type Role struct {
	ID          int64    `json:"id"`
	TenantID    string   `json:"tenant_id"`
	Code        string   `json:"code"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
}

// Permission is one grantable permission code.
type Permission struct {
	Code string `json:"code"`
}

// ListUsers returns administrative accounts with roles filtered to the requested tenant.
func (s *Store) ListUsers(ctx context.Context, tenantID string) ([]AdminUser, error) {
	if tenantID == "" {
		return nil, ErrRBACInvalid
	}
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.username, u.status, COALESCE((
			SELECT array_agg(r.code ORDER BY r.code) FROM `+s.adminSchema+`.admin_user_roles ur
			JOIN `+s.adminSchema+`.roles r ON r.id=ur.role_id
			WHERE ur.user_id=u.id AND r.tenant_id=$1
		), '{}')
		FROM `+s.adminSchema+`.admin_users u ORDER BY u.id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("admin: list users: %w", err)
	}
	defer rows.Close()
	users := make([]AdminUser, 0)
	for rows.Next() {
		var user AdminUser
		if err := rows.Scan(&user.ID, &user.Username, &user.Status, &user.Roles); err != nil {
			return nil, fmt.Errorf("admin: scan user: %w", err)
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// ListRoles returns roles and permissions visible in one tenant.
func (s *Store) ListRoles(ctx context.Context, tenantID string) ([]Role, error) {
	if tenantID == "" {
		return nil, ErrRBACInvalid
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.tenant_id, r.code, r.name, COALESCE((
			SELECT array_agg(p.code ORDER BY p.code) FROM `+s.adminSchema+`.role_permissions rp
			JOIN `+s.adminSchema+`.permissions p ON p.code=rp.permission_code
			WHERE rp.role_id=r.id
		), '{}')
		FROM `+s.adminSchema+`.roles r WHERE r.tenant_id=$1 ORDER BY r.id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("admin: list roles: %w", err)
	}
	defer rows.Close()
	roles := make([]Role, 0)
	for rows.Next() {
		var role Role
		if err := rows.Scan(&role.ID, &role.TenantID, &role.Code, &role.Name, &role.Permissions); err != nil {
			return nil, fmt.Errorf("admin: scan role: %w", err)
		}
		roles = append(roles, role)
	}
	return roles, rows.Err()
}

// ListPermissions returns the global permission catalog.
func (s *Store) ListPermissions(ctx context.Context) ([]Permission, error) {
	rows, err := s.pool.Query(ctx, `SELECT code FROM `+s.adminSchema+`.permissions ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("admin: list permissions: %w", err)
	}
	defer rows.Close()
	permissions := make([]Permission, 0)
	for rows.Next() {
		var permission Permission
		if err := rows.Scan(&permission.Code); err != nil {
			return nil, err
		}
		permissions = append(permissions, permission)
	}
	return permissions, rows.Err()
}

// BindUserRole idempotently grants a tenant role to an existing account.
func (s *Store) BindUserRole(ctx context.Context, tenantID string, userID, roleID int64, actor string) error {
	if tenantID == "" || userID <= 0 || roleID <= 0 || actor == "" {
		return ErrRBACInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var userExists, roleInTenant bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+s.adminSchema+`.admin_users WHERE id=$1 AND status=1)`, userID).Scan(&userExists); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+s.adminSchema+`.roles WHERE id=$1 AND tenant_id=$2)`, roleID, tenantID).Scan(&roleInTenant); err != nil {
		return err
	}
	if !userExists || !roleInTenant {
		return ErrRBACNotFound
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO `+s.adminSchema+`.admin_user_roles (user_id,role_id,assigned_by)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, userID, roleID, actor); err != nil {
		return fmt.Errorf("admin: bind role: %w", err)
	}
	return tx.Commit(ctx)
}

// UnbindUserRole removes a grant only when the role belongs to the tenant.
func (s *Store) UnbindUserRole(ctx context.Context, tenantID string, userID, roleID int64) error {
	if tenantID == "" || userID <= 0 || roleID <= 0 {
		return ErrRBACInvalid
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM `+s.adminSchema+`.admin_user_roles ur
		USING `+s.adminSchema+`.roles r
		WHERE ur.user_id=$1 AND ur.role_id=r.id AND r.id=$2 AND r.tenant_id=$3`, userID, roleID, tenantID)
	if err != nil {
		return fmt.Errorf("admin: unbind role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRBACNotFound
	}
	return nil
}

func (s *Store) registerRBACRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/rbac/users", s.handleListUsers)
	mux.HandleFunc("GET /v1/admin/rbac/roles", s.handleListRoles)
	mux.HandleFunc("GET /v1/admin/rbac/permissions", s.handleListPermissions)
	mux.HandleFunc("PUT /v1/admin/rbac/users/{user_id}/roles", s.handleBindRole)
	mux.HandleFunc("DELETE /v1/admin/rbac/users/{user_id}/roles/{role_id}", s.handleUnbindRole)
}

func (s *Store) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.ListUsers(r.Context(), strings.TrimSpace(r.URL.Query().Get("tenant_id")))
	if err != nil {
		writeRBACError(w, err)
		return
	}
	writeRBACJSON(w, http.StatusOK, users)
}

func (s *Store) handleListRoles(w http.ResponseWriter, r *http.Request) {
	roles, err := s.ListRoles(r.Context(), strings.TrimSpace(r.URL.Query().Get("tenant_id")))
	if err != nil {
		writeRBACError(w, err)
		return
	}
	writeRBACJSON(w, http.StatusOK, roles)
}

func (s *Store) handleListPermissions(w http.ResponseWriter, r *http.Request) {
	permissions, err := s.ListPermissions(r.Context())
	if err != nil {
		writeRBACError(w, err)
		return
	}
	writeRBACJSON(w, http.StatusOK, permissions)
}

func (s *Store) handleBindRole(w http.ResponseWriter, r *http.Request) {
	userID, ok := parseRBACPathID(w, r.PathValue("user_id"))
	if !ok {
		return
	}
	var body struct {
		TenantID string `json:"tenant_id"`
		RoleID   int64  `json:"role_id"`
	}
	if !decodeRBACJSON(w, r, &body) {
		return
	}
	if err := s.BindUserRole(r.Context(), strings.TrimSpace(body.TenantID), userID, body.RoleID, adminActor(r)); err != nil {
		writeRBACError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Store) handleUnbindRole(w http.ResponseWriter, r *http.Request) {
	userID, ok := parseRBACPathID(w, r.PathValue("user_id"))
	if !ok {
		return
	}
	roleID, ok := parseRBACPathID(w, r.PathValue("role_id"))
	if !ok {
		return
	}
	if err := s.UnbindUserRole(r.Context(), strings.TrimSpace(r.URL.Query().Get("tenant_id")), userID, roleID); err != nil {
		writeRBACError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseRBACPathID(w http.ResponseWriter, raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid id")
		return 0, false
	}
	return id, true
}

func decodeRBACJSON(w http.ResponseWriter, r *http.Request, dest any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON body")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON body")
		return false
	}
	return true
}

func writeRBACError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrRBACInvalid):
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid RBAC request")
	case errors.Is(err, ErrRBACNotFound), errors.Is(err, pgx.ErrNoRows):
		writeKYCError(w, http.StatusNotFound, "RBAC_NOT_FOUND", "RBAC subject not found")
	default:
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "RBAC operation failed")
	}
}

func writeRBACJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
