package admin

import (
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

// AdminUser is an administrative principal visible within a tenant through
// its role bindings. Authentication secrets are deliberately not represented.
type AdminUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Status   int16  `json:"status"`
	Roles    []Role `json:"roles"`
}

// Role is a tenant-scoped role and its sorted permission codes.
type Role struct {
	ID          int64    `json:"id"`
	TenantID    string   `json:"tenant_id"`
	Code        string   `json:"code"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
}

// Permission is a globally seeded RBAC permission code.
type Permission struct {
	Code string `json:"code"`
}

var (
	// ErrInvalidRBACRequest identifies invalid tenant or numeric identifiers.
	ErrInvalidRBACRequest = errors.New("admin: invalid RBAC request")
	// ErrAdminUserNotFound avoids disclosing principals across tenant bindings.
	ErrAdminUserNotFound = errors.New("admin: admin user not found")
	// ErrRoleNotFound avoids disclosing roles belonging to another tenant.
	ErrRoleNotFound = errors.New("admin: role not found")
)

func roleColumns(s *Store) string {
	return `r.id, r.tenant_id, r.code, r.name,
	ARRAY(
		SELECT p.code
		FROM ` + s.table("role_permissions") + ` rp
		JOIN ` + s.table("permissions") + ` p ON p.code = rp.permission_code
		WHERE rp.tenant_id = r.tenant_id AND rp.role_id = r.id
		ORDER BY p.code
	)`
}

// ListAdminUsers returns only principals with a role binding in tenantID.
func (s *Store) ListAdminUsers(ctx context.Context, tenantID string) ([]AdminUser, error) {
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", ErrInvalidRBACRequest)
	}
	query := `SELECT u.id, u.username, u.status, ` + roleColumns(s) + `
		FROM ` + s.table("admin_users") + ` u
		JOIN ` + s.table("admin_user_roles") + ` ur
			ON ur.admin_user_id = u.id AND ur.tenant_id = $1
		JOIN ` + s.table("roles") + ` r
			ON r.id = ur.role_id AND r.tenant_id = ur.tenant_id
		ORDER BY u.id, r.id`
	rows, err := s.pool.Query(ctx, query, tenantID)
	if err != nil {
		return nil, fmt.Errorf("admin: list admin users: %w", err)
	}
	defer rows.Close()

	users := make([]AdminUser, 0)
	for rows.Next() {
		var user AdminUser
		var role Role
		if err := rows.Scan(&user.ID, &user.Username, &user.Status,
			&role.ID, &role.TenantID, &role.Code, &role.Name, &role.Permissions); err != nil {
			return nil, fmt.Errorf("admin: scan admin user: %w", err)
		}
		if len(users) == 0 || users[len(users)-1].ID != user.ID {
			user.Roles = make([]Role, 0, 1)
			users = append(users, user)
		}
		users[len(users)-1].Roles = append(users[len(users)-1].Roles, role)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("admin: iterate admin users: %w", err)
	}
	return users, nil
}

// ListRoles lists a tenant's roles with their sorted permissions.
func (s *Store) ListRoles(ctx context.Context, tenantID string) ([]Role, error) {
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", ErrInvalidRBACRequest)
	}
	query := `SELECT ` + roleColumns(s) + `
		FROM ` + s.table("roles") + ` r
		WHERE r.tenant_id = $1
		ORDER BY r.id`
	rows, err := s.pool.Query(ctx, query, tenantID)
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("admin: iterate roles: %w", err)
	}
	return roles, nil
}

// ListPermissions lists global permission codes in deterministic order.
func (s *Store) ListPermissions(ctx context.Context) ([]Permission, error) {
	rows, err := s.pool.Query(ctx, `SELECT code FROM `+s.table("permissions")+` ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("admin: list permissions: %w", err)
	}
	defer rows.Close()

	permissions := make([]Permission, 0)
	for rows.Next() {
		var permission Permission
		if err := rows.Scan(&permission.Code); err != nil {
			return nil, fmt.Errorf("admin: scan permission: %w", err)
		}
		permissions = append(permissions, permission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("admin: iterate permissions: %w", err)
	}
	return permissions, nil
}

// BindUserRole idempotently binds an existing principal to a role owned by the
// same tenant. Both existence checks and the insert share one transaction.
func (s *Store) BindUserRole(ctx context.Context, tenantID string, userID, roleID int64) error {
	if err := validateRoleBinding(tenantID, userID, roleID); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("admin: begin bind user role: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := roleExists(ctx, tx, s, tenantID, roleID); err != nil {
		return err
	}
	if err := adminUserExists(ctx, tx, s, userID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO `+s.table("admin_user_roles")+`
		(tenant_id, admin_user_id, role_id) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, admin_user_id, role_id) DO NOTHING`, tenantID, userID, roleID)
	if err != nil {
		return fmt.Errorf("admin: bind user role: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("admin: commit bind user role: %w", err)
	}
	return nil
}

// UnbindUserRole idempotently removes a tenant-owned role binding. The role is
// checked in the same transaction to avoid cross-tenant probing.
func (s *Store) UnbindUserRole(ctx context.Context, tenantID string, userID, roleID int64) error {
	if err := validateRoleBinding(tenantID, userID, roleID); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("admin: begin unbind user role: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := roleExists(ctx, tx, s, tenantID, roleID); err != nil {
		return err
	}
	if err := adminUserExists(ctx, tx, s, userID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM `+s.table("admin_user_roles")+`
		WHERE tenant_id = $1 AND admin_user_id = $2 AND role_id = $3`, tenantID, userID, roleID)
	if err != nil {
		return fmt.Errorf("admin: unbind user role: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("admin: commit unbind user role: %w", err)
	}
	return nil
}

type roleQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func validateRoleBinding(tenantID string, userID, roleID int64) error {
	if tenantID == "" || userID <= 0 || roleID <= 0 {
		return fmt.Errorf("%w: tenant_id and positive ids are required", ErrInvalidRBACRequest)
	}
	return nil
}

func roleExists(ctx context.Context, tx roleQuerier, s *Store, tenantID string, roleID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM `+s.table("roles")+` WHERE tenant_id = $1 AND id = $2`, tenantID, roleID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %d", ErrRoleNotFound, roleID)
	}
	if err != nil {
		return fmt.Errorf("admin: check role tenant: %w", err)
	}
	return nil
}

func adminUserExists(ctx context.Context, tx roleQuerier, s *Store, userID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM `+s.table("admin_users")+` WHERE id = $1`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %d", ErrAdminUserNotFound, userID)
	}
	if err != nil {
		return fmt.Errorf("admin: check admin user: %w", err)
	}
	return nil
}

func (s *Store) handleListAdminUsers(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	users, err := s.ListAdminUsers(r.Context(), tenantID)
	if err != nil {
		writeRBACOperationError(w, "failed to list admin users")
		return
	}
	writeList(w, users, "")
}

func (s *Store) handleListRoles(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	roles, err := s.ListRoles(r.Context(), tenantID)
	if err != nil {
		writeRBACOperationError(w, "failed to list roles")
		return
	}
	writeList(w, roles, "")
}

func (s *Store) handleListPermissions(w http.ResponseWriter, r *http.Request) {
	permissions, err := s.ListPermissions(r.Context())
	if err != nil {
		writeRBACOperationError(w, "failed to list permissions")
		return
	}
	writeList(w, permissions, "")
}

func (s *Store) handleBindUserRole(w http.ResponseWriter, r *http.Request) {
	userID, ok := rbacPathID(r, "id")
	if !ok {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "id must be a positive integer")
		return
	}
	var request struct {
		TenantID string `json:"tenant_id"`
		RoleID   int64  `json:"role_id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "body must be a JSON object")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "body must contain one JSON object")
		return
	}
	request.TenantID = strings.TrimSpace(request.TenantID)
	if request.TenantID == "" || request.RoleID <= 0 {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and positive role_id are required")
		return
	}
	if err := s.BindUserRole(r.Context(), request.TenantID, userID, request.RoleID); err != nil {
		writeRBACMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Store) handleUnbindUserRole(w http.ResponseWriter, r *http.Request) {
	userID, ok := rbacPathID(r, "id")
	if !ok {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "id must be a positive integer")
		return
	}
	roleID, ok := rbacPathID(r, "role_id")
	if !ok {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "role_id must be a positive integer")
		return
	}
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	if err := s.UnbindUserRole(r.Context(), tenantID, userID, roleID); err != nil {
		writeRBACMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func rbacPathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func writeRBACMutationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrRoleNotFound):
		writeRBACError(w, http.StatusNotFound, "ROLE_NOT_FOUND", "role not found")
	case errors.Is(err, ErrAdminUserNotFound):
		writeRBACError(w, http.StatusNotFound, "ADMIN_USER_NOT_FOUND", "admin user not found")
	case errors.Is(err, ErrInvalidRBACRequest):
		writeRBACError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid RBAC request")
	default:
		writeRBACOperationError(w, "failed to update role binding")
	}
}

func writeRBACOperationError(w http.ResponseWriter, message string) {
	writeRBACError(w, http.StatusInternalServerError, "INTERNAL_ERROR", message)
}

func writeRBACError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(adminErrorResponse{Error: adminError{Code: code, Message: message}})
}
