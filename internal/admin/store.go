// Package admin provides read-only operational queries and request auditing.
package admin

import (
	"fmt"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Config names the schemas read by the administrative store.
type Config struct {
	DepositSchema  string
	WithdrawSchema string
	GameSchema     string
	AuthSchema     string
	AuditSchema    string
}

// Store serves administrative reads from domain schemas and writes audit rows.
type Store struct {
	pool           *pgxpool.Pool
	depositSchema  string
	withdrawSchema string
	gameSchema     string
	authSchema     string
	auditSchema    string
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
	return &Store{
		pool:           pool,
		depositSchema:  quoteIdentifier(cfg.DepositSchema),
		withdrawSchema: quoteIdentifier(cfg.WithdrawSchema),
		gameSchema:     quoteIdentifier(cfg.GameSchema),
		authSchema:     quoteIdentifier(cfg.AuthSchema),
		auditSchema:    quoteIdentifier(cfg.AuditSchema),
	}, nil
}

// NewHandler returns the authenticated and audited administrative HTTP handler.
func (s *Store) NewHandler(token, actor string, extra ...func(*http.ServeMux)) http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	for _, register := range extra {
		if register != nil {
			register(mux)
		}
	}
	return Audit(s, Authenticate(token, actor, mux))
}

func (s *Store) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/deposits", s.handleDeposits)
	mux.HandleFunc("GET /v1/admin/withdrawals", s.handleWithdrawals)
	mux.HandleFunc("GET /v1/admin/bets", s.handleBets)
	mux.HandleFunc("GET /v1/admin/diffs", s.handleDiffs)
	mux.HandleFunc("GET /v1/admin/users", s.handleUsers)
}

func validIdentifier(value string) bool {
	return len(value) > 0 && len(value) <= 63 && identifierPattern.MatchString(value)
}

func quoteIdentifier(value string) string {
	return `"` + value + `"`
}
