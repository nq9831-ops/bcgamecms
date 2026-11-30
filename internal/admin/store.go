// Package admin provides read-only operational queries and request auditing.
package admin

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"bcgame/internal/gamecatalog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config names the schemas read by the administrative store.
type Config struct {
	DepositSchema  string
	WithdrawSchema string
	GameSchema     string
	AuthSchema     string
	AuditSchema    string
	AdminSchema    string
	BootstrapActor string
}

// Store serves administrative reads from domain schemas and writes audit rows.
type Store struct {
	pool           *pgxpool.Pool
	depositSchema  string
	withdrawSchema string
	gameSchema     string
	authSchema     string
	auditSchema    string
	adminSchema    string
	bootstrapActor string
	gameCatalog    *gamecatalog.Store
	responsible    ResponsibleService
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// NewStore validates schema identifiers and returns an administrative store.
func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("admin: nil pool")
	}
	for name, value := range map[string]string{
		"deposit schema":  cfg.DepositSchema,
		"withdraw schema": cfg.WithdrawSchema,
		"game schema":     cfg.GameSchema,
		"auth schema":     cfg.AuthSchema,
		"audit schema":    cfg.AuditSchema,
	} {
		if !validIdentifier(value) {
			return nil, fmt.Errorf("admin: invalid %s %q", name, value)
		}
	}
	if cfg.AdminSchema != "" && !validIdentifier(cfg.AdminSchema) {
		return nil, fmt.Errorf("admin: invalid admin schema %q", cfg.AdminSchema)
	}
	catalog, err := gamecatalog.NewStore(pool, gamecatalog.Config{Schema: cfg.GameSchema})
	if err != nil {
		return nil, fmt.Errorf("admin: game catalog: %w", err)
	}
	return &Store{
		pool:           pool,
		depositSchema:  pgx.Identifier{cfg.DepositSchema}.Sanitize(),
		withdrawSchema: pgx.Identifier{cfg.WithdrawSchema}.Sanitize(),
		gameSchema:     pgx.Identifier{cfg.GameSchema}.Sanitize(),
		authSchema:     pgx.Identifier{cfg.AuthSchema}.Sanitize(),
		auditSchema:    pgx.Identifier{cfg.AuditSchema}.Sanitize(),
		adminSchema:    cfg.AdminSchema,
		bootstrapActor: strings.TrimSpace(cfg.BootstrapActor),
		gameCatalog:    catalog,
	}, nil
}

// WithResponsible injects the responsible-gambling service backing the RG
// admin routes. A nil service leaves those routes answering 503.
func (s *Store) WithResponsible(service ResponsibleService) *Store {
	s.responsible = service
	return s
}

// NewHandler returns the authenticated and audited administrative HTTP handler.
func (s *Store) NewHandler(token, actor string, extra ...func(*http.ServeMux)) http.Handler {
	s.bootstrapActor = strings.TrimSpace(actor)
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	for _, register := range extra {
		if register != nil {
			register(mux)
		}
	}
	return Audit(s, Authenticate(token, actor, s.authorizeRoutes(mux)))
}

func (s *Store) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/deposits", s.handleDeposits)
	mux.HandleFunc("GET /v1/admin/withdrawals", s.handleWithdrawals)
	mux.HandleFunc("GET /v1/admin/bets", s.handleBets)
	mux.HandleFunc("GET /v1/admin/diffs", s.handleDiffs)
	mux.HandleFunc("GET /v1/admin/users", s.handleUsers)
	mux.HandleFunc("GET /v1/admin/games", s.handleListGames)
	mux.HandleFunc("PATCH /v1/admin/games/{id}/display", s.handleSetGameDisplay)
	mux.HandleFunc("PATCH /v1/admin/games/{id}/accepting", s.handleSetGameAccepting)
	mux.HandleFunc("GET /v1/admin/rbac/users", s.handleListAdminUsers)
	mux.HandleFunc("GET /v1/admin/rbac/roles", s.handleListRoles)
	mux.HandleFunc("GET /v1/admin/rbac/permissions", s.handleListPermissions)
	mux.HandleFunc("POST /v1/admin/rbac/users/{id}/roles", s.handleBindUserRole)
	mux.HandleFunc("DELETE /v1/admin/rbac/users/{id}/roles/{role_id}", s.handleUnbindUserRole)
	mux.HandleFunc("GET /v1/admin/rg/users/{id}", s.handleRGAdminStatus)
	mux.HandleFunc("POST /v1/admin/rg/users/{id}/limits", s.handleRGAdminSetLimit)
	mux.HandleFunc("POST /v1/admin/rg/users/{id}/cooling-off", s.handleRGAdminCoolingOff)
}

func validIdentifier(value string) bool {
	return len(value) > 0 && len(value) <= 63 && identifierPattern.MatchString(value)
}

// table qualifies RBAC tables when configured and otherwise preserves the
// connection's existing search_path for bootstrap-only callers.
func (s *Store) table(name string) string {
	if s.adminSchema == "" {
		return pgx.Identifier{name}.Sanitize()
	}
	return pgx.Identifier{s.adminSchema, name}.Sanitize()
}
