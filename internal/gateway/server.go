// Package gateway aggregates the domain stores behind the public /v1 API:
// routing, session authentication, rate limiting and the 09 envelopes.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/deposit"
	"bcgame/internal/game"
	"bcgame/internal/ledger"
	"bcgame/internal/withdraw"
)

const (
	readyTimeout   = 2 * time.Second
	maxRequestBody = 1 << 20
)

// Options carries the fully assembled dependencies. Every store is required:
// the gateway owns no data of its own.
type Options struct {
	Config   Config
	Logger   *slog.Logger
	Auth     *auth.Service
	Ledger   *ledger.Store
	Deposit  *deposit.Store
	Withdraw *withdraw.Store
	Game     *game.Store
	Sessions *SessionStore
	Users    *UserStore
	Wallets  *WalletStore
	Rounds   *RoundStore
	Bets     *BetStore
	Payees   *WithdrawalStore
	Ready    []Pinger
}

// Server owns the /v1 routing table and is safe for concurrent use.
type Server struct {
	cfg         Config
	logger      *slog.Logger
	auth        *auth.Service
	ledger      *ledger.Store
	deposit     *deposit.Store
	withdraw    *withdraw.Store
	game        *game.Store
	sessions    *SessionStore
	users       *UserStore
	wallets     *WalletStore
	rounds      *RoundStore
	bets        *BetStore
	withdrawals *WithdrawalStore
	ready       []Pinger
	limiter     *api.Limiter
	handler     http.Handler
}

// NewServer validates the dependencies and builds the routing table.
func NewServer(opts Options) (*Server, error) {
	switch {
	case opts.Auth == nil:
		return nil, errors.New("gateway: Auth is required")
	case opts.Ledger == nil:
		return nil, errors.New("gateway: Ledger is required")
	case opts.Deposit == nil:
		return nil, errors.New("gateway: Deposit is required")
	case opts.Withdraw == nil:
		return nil, errors.New("gateway: Withdraw is required")
	case opts.Game == nil:
		return nil, errors.New("gateway: Game is required")
	case opts.Sessions == nil || opts.Users == nil || opts.Wallets == nil ||
		opts.Rounds == nil || opts.Bets == nil || opts.Payees == nil:
		return nil, errors.New("gateway: read stores are required")
	case opts.Config.DefaultTenant == "" || opts.Config.DefaultCurrency == "":
		return nil, errors.New("gateway: DefaultTenant and DefaultCurrency are required")
	}
	if err := opts.Config.RateLimits.Validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		cfg:         opts.Config,
		logger:      logger,
		auth:        opts.Auth,
		ledger:      opts.Ledger,
		deposit:     opts.Deposit,
		withdraw:    opts.Withdraw,
		game:        opts.Game,
		sessions:    opts.Sessions,
		users:       opts.Users,
		wallets:     opts.Wallets,
		rounds:      opts.Rounds,
		bets:        opts.Bets,
		withdrawals: opts.Payees,
		ready:       opts.Ready,
		limiter:     api.NewLimiter(opts.Config.RateLimits),
	}
	mux := http.NewServeMux()
	s.routes(mux)
	s.handler = api.RequestID(api.Logging(logger, api.Recover(logger, mux)))
	return s, nil
}

// Handler returns the full middleware chain.
func (s *Server) Handler() http.Handler { return s.handler }

// PublicRoutes lists every route that must not require a bearer token. Tests
// assert the authenticated routes stay in sync with this list.
var PublicRoutes = []string{
	"POST /v1/auth/register",
	"POST /v1/auth/login",
	"POST /v1/deposits/callback",
	"GET /healthz",
	"GET /readyz",
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.Handle("GET /healthz", http.HandlerFunc(s.handleHealthz))
	mux.Handle("/healthz", http.HandlerFunc(s.handleMethodNotAllowed))
	mux.Handle("GET /readyz", http.HandlerFunc(s.handleReadyz))
	mux.Handle("/readyz", http.HandlerFunc(s.handleMethodNotAllowed))

	s.public(mux, http.MethodPost, "/v1/auth/register", s.handleRegister)
	s.public(mux, http.MethodPost, "/v1/auth/login", s.handleLogin)
	s.public(mux, http.MethodPost, "/v1/deposits/callback", s.handleDepositCallback)

	s.private(mux, http.MethodGet, "/v1/me", s.handleMe)
	s.private(mux, http.MethodGet, "/v1/wallets", s.handleWallets)
	s.private(mux, http.MethodPost, "/v1/deposits", s.handleCreateDeposit)
	s.private(mux, http.MethodPost, "/v1/withdrawals", s.handleCreateWithdrawal)
	s.private(mux, http.MethodGet, "/v1/withdrawals/{id}", s.handleGetWithdrawal)
	s.private(mux, http.MethodPost, "/v1/bets", s.handlePlaceBet)
	s.private(mux, http.MethodGet, "/v1/bets/{id}", s.handleGetBet)
	s.private(mux, http.MethodGet, "/v1/bets/{id}/settlement", s.handleGetSettlement)
	s.private(mux, http.MethodGet, "/v1/tables/{id}/rounds", s.handleRounds)
	s.private(mux, http.MethodGet, "/v1/tables/{id}/rounds/current", s.handleCurrentRound)

	mux.Handle("/", http.HandlerFunc(s.handleNotFound))
}

// public registers a route limited only by IP (no identity exists yet) plus a
// method-less fallback so wrong verbs get the JSON 405 envelope.
func (s *Server) public(mux *http.ServeMux, method, pattern string, h http.HandlerFunc) {
	mux.Handle(method+" "+pattern, s.limiter.Middleware(h))
	mux.Handle(pattern, http.HandlerFunc(s.handleMethodNotAllowed))
}

// private registers a route behind the session middleware and the rate
// limiter (all three dimensions).
func (s *Server) private(mux *http.ServeMux, method, pattern string, h http.HandlerFunc) {
	mux.Handle(method+" "+pattern, s.authenticate(s.limiter.Middleware(h)))
	mux.Handle(pattern, http.HandlerFunc(s.handleMethodNotAllowed))
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "not found")
}

func (s *Server) handleMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	api.WriteError(w, r, http.StatusMethodNotAllowed, api.CodeMethodNotAllowed, "method not allowed")
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeStatus(w, http.StatusOK, "ok")
}

// handleReadyz reports ready only when every configured pool answers a ping.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()
	for _, p := range s.ready {
		if err := p.Ping(ctx); err != nil {
			s.logger.Warn("gateway: readiness probe failed",
				"request_id", api.RequestIDFromContext(r.Context()), "err", err)
			writeStatus(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
	}
	writeStatus(w, http.StatusOK, "ready")
}

func writeStatus(w http.ResponseWriter, status int, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"status":%q}`+"\n", value)
}
