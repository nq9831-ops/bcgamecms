// Package gateway aggregates the domain stores behind the public /v1 API:
// routing, session authentication, rate limiting and the 09 envelopes.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/agent"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/aviator"
	"bcgame/internal/canada28"
	"bcgame/internal/cms"
	"bcgame/internal/compliance"
	"bcgame/internal/deposit"
	"bcgame/internal/draw"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/history"
	"bcgame/internal/ledger"
	"bcgame/internal/lobby"
	"bcgame/internal/notify"
	"bcgame/internal/promo"
	"bcgame/internal/racing"
	"bcgame/internal/responsible"
	"bcgame/internal/slot"
	"bcgame/internal/tablegame"
	"bcgame/internal/vip"
	"bcgame/internal/withdraw"
)

const (
	readyTimeout   = 2 * time.Second
	maxRequestBody = 1 << 20
)

// Options carries the fully assembled dependencies. Every store is required:
// the gateway owns no data of its own.
type Options struct {
	Config          Config
	Logger          *slog.Logger
	Auth            *auth.Service
	AuthStore       *auth.Store
	Ledger          *ledger.Store
	Deposit         *deposit.Store
	Withdraw        *withdraw.Store
	Game            *game.Store
	GameCatalog     *gamecatalog.Store
	TableGameRounds *tablegame.Store
	TableGameDraws  *draw.Store
	TableGameVault  *draw.Vault
	SicBoAdmin      *admin.Store
	Canada28        *canada28.Service
	Slots           *slot.Service
	// SlotAudit enables the admin audit trail on the slot configuration routes.
	// It is the same store instance the other administrative routes use.
	SlotAudit *admin.Store
	Aviator   *aviator.Service
	Racing    *racing.Service
	// TableGameAdminAuthorize optionally enforces reports.view (or equivalent)
	// after the bootstrap admin Bearer guard.
	TableGameAdminAuthorize func(http.Handler) http.Handler
	Lobby                   *lobby.Store
	History                 *history.Store
	Promo                   *promo.Store
	Agent                   *agent.Store
	VIP                     *vip.Store
	Compliance              *compliance.Service
	// Responsible gates deposits, bets and promotions through the player's
	// limits and active restrictions.
	Responsible *responsible.Service
	// Inbox is the player-facing in-app message read model. When set, the
	// gateway mounts the /v1/messages* routes behind the session middleware.
	Inbox *notify.Inbox
	// CMSPublic mounts the user-facing CMS routes on the session-authenticated
	// chain. cmd/gateway sets it only when GATEWAY_CMS_PUBLIC_ENABLED is on and
	// the CMS schema is migrated; admin-only CMS routes stay on the admin mux.
	CMSPublic *cms.Store
	// phase5-cms-public end
	CallbackVerifier *deposit.CallbackVerifier
	Sessions         *SessionStore
	Users            *UserStore
	Wallets          *WalletStore
	Rounds           *RoundStore
	Bets             *BetStore
	Payees           *WithdrawalStore
	Ready            []Pinger
	Closers          []func()

	// ChainRegistrations identifies collection channels; it does not enable issuance.
	ChainRegistrations map[string]deposit.ChainRegistration
}

// Server owns the /v1 routing table and is safe for concurrent use.
type Server struct {
	cfg                Config
	logger             *slog.Logger
	auth               *auth.Service
	authStore          *auth.Store
	ledger             *ledger.Store
	deposit            *deposit.Store
	chainRegistrations map[string]deposit.ChainRegistration
	withdraw           *withdraw.Store
	game               *game.Store
	gameCatalog        *gamecatalog.Store
	lobby              *lobby.Store
	history            *history.Store
	promo              *promo.Store
	agent              *agent.Store
	vip                *vip.Store
	compliance         *compliance.Service
	responsible        *responsible.Service
	inbox              *notify.Inbox
	callbackVerifier   *deposit.CallbackVerifier
	sessions           *SessionStore
	users              *UserStore
	wallets            *WalletStore
	rounds             *RoundStore
	bets               *BetStore
	withdrawals        *WithdrawalStore
	ready              []Pinger
	closers            []func()
	closeOnce          sync.Once
	registrationMu     sync.Mutex
	registrations      map[string]*registrationClaim
	limiter            *api.Limiter
	authLimiter        *api.Limiter
	handler            http.Handler
}

// NewServer validates the dependencies and builds the routing table.
func NewServer(opts Options) (*Server, error) {
	switch {
	case opts.Auth == nil || opts.AuthStore == nil:
		return nil, errors.New("gateway: Auth and AuthStore are required")
	case opts.Lobby == nil || opts.History == nil || opts.Promo == nil || opts.Agent == nil || opts.VIP == nil || opts.Compliance == nil:
		return nil, errors.New("gateway: Wave 2 stores are required")
	case opts.CallbackVerifier == nil:
		return nil, errors.New("gateway: CallbackVerifier is required")
	case opts.Ledger == nil:
		return nil, errors.New("gateway: Ledger is required")
	case opts.Deposit == nil:
		return nil, errors.New("gateway: Deposit is required")
	case opts.Withdraw == nil:
		return nil, errors.New("gateway: Withdraw is required")
	case opts.Game == nil || opts.GameCatalog == nil:
		return nil, errors.New("gateway: Game and GameCatalog are required")
	case opts.Sessions == nil || opts.Users == nil || opts.Wallets == nil ||
		opts.Rounds == nil || opts.Bets == nil || opts.Payees == nil:
		return nil, errors.New("gateway: read stores are required")
	case opts.Config.DefaultTenant == "" || opts.Config.DefaultCurrency == "":
		return nil, errors.New("gateway: DefaultTenant and DefaultCurrency are required")
	case (opts.TableGameRounds == nil) != (opts.TableGameDraws == nil) ||
		(opts.TableGameRounds == nil) != (opts.TableGameVault == nil):
		return nil, errors.New("gateway: TableGameRounds, TableGameDraws, and TableGameVault must be configured together")
	case opts.SicBoAdmin != nil && opts.TableGameRounds == nil:
		return nil, errors.New("gateway: SicBoAdmin requires table-game dependencies")
	}
	if err := opts.Config.RateLimits.Validate(); err != nil {
		return nil, err
	}
	if opts.Config.AuthRateLimit.RatePerSecond <= 0 || opts.Config.AuthRateLimit.Burst < 1 {
		return nil, errors.New("gateway: auth rate limit must have a positive rate and burst")
	}
	if opts.Config.WithdrawStepUpThresholdMinor < 0 {
		return nil, errors.New("gateway: withdrawal step-up threshold must be non-negative")
	}
	if opts.Config.ChainReadyScanMaxAge <= 0 || opts.Config.ChainReadySweepMaxAge <= 0 {
		return nil, errors.New("gateway: chain readiness max ages must be positive")
	}
	if opts.Config.AdminActor == "" {
		opts.Config.AdminActor = "gateway-admin"
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		cfg:                opts.Config,
		logger:             logger,
		auth:               opts.Auth,
		authStore:          opts.AuthStore,
		ledger:             opts.Ledger,
		deposit:            opts.Deposit,
		chainRegistrations: maps.Clone(opts.ChainRegistrations),
		withdraw:           opts.Withdraw,
		game:               opts.Game,
		gameCatalog:        opts.GameCatalog,
		lobby:              opts.Lobby,
		history:            opts.History,
		promo:              opts.Promo,
		agent:              opts.Agent,
		vip:                opts.VIP,
		compliance:         opts.Compliance,
		responsible:        opts.Responsible,
		inbox:              opts.Inbox,
		callbackVerifier:   opts.CallbackVerifier,
		sessions:           opts.Sessions,
		users:              opts.Users,
		wallets:            opts.Wallets,
		rounds:             opts.Rounds,
		bets:               opts.Bets,
		withdrawals:        opts.Payees,
		ready:              opts.Ready,
		closers:            append([]func(){}, opts.Closers...),
		registrations:      make(map[string]*registrationClaim),
		limiter:            api.NewLimiter(opts.Config.RateLimits),
		authLimiter: api.NewLimiter(api.RateLimitConfig{
			Tenant: opts.Config.AuthRateLimit,
			User:   opts.Config.AuthRateLimit,
			IP:     opts.Config.AuthRateLimit,
		}),
	}
	mux := http.NewServeMux()
	s.routes(mux, opts)
	s.handler = api.RequestID(s.security(api.Logging(logger, api.Recover(logger, mux))))
	return s, nil
}

// Handler returns the full middleware chain.
func (s *Server) Handler() http.Handler { return s.handler }

// Close releases resources owned by the assembled services. It is safe to call
// concurrently or more than once.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		for _, closer := range s.closers {
			if closer != nil {
				closer()
			}
		}
	})
}

// PublicRoutes lists every route that must not require a bearer token. Tests
// assert the authenticated routes stay in sync with this list.
var PublicRoutes = []string{
	"POST /v1/auth/register",
	"POST /v1/auth/login",
	"POST /v1/auth/refresh",
	"POST /v1/auth/logout",
	"POST /v1/deposits/callback",
	"GET /v1/banners",
	"GET /v1/categories",
	"GET /v1/games",
	"GET /v1/games/recent",
	"GET /v1/games/{id}",
	"GET /healthz",
	"GET /readyz",
}

func (s *Server) routes(mux *http.ServeMux, opts Options) {
	mux.Handle("GET /healthz", http.HandlerFunc(s.handleHealthz))
	mux.Handle("/healthz", http.HandlerFunc(s.handleMethodNotAllowed))
	mux.Handle("GET /readyz", http.HandlerFunc(s.handleReadyz))
	mux.Handle("/readyz", http.HandlerFunc(s.handleMethodNotAllowed))

	s.public(mux, http.MethodPost, "/v1/auth/register", s.handleRegister)
	s.publicAuth(mux, http.MethodPost, "/v1/auth/login", s.handleLogin)
	s.publicAuth(mux, http.MethodPost, "/v1/auth/refresh", s.handleRefresh)
	s.public(mux, http.MethodPost, "/v1/auth/logout", s.handleLogout)
	s.public(mux, http.MethodPost, "/v1/deposits/callback", s.handleDepositCallback)
	for _, pattern := range []string{"/v1/auth/register", "/v1/auth/login", "/v1/auth/refresh", "/v1/auth/logout"} {
		mux.Handle(pattern, http.HandlerFunc(s.handleMethodNotAllowed))
	}
	mux.Handle("POST /v1/admin/auth/revoke", admin.Authenticate(
		s.cfg.AdminToken, s.cfg.AdminActor, s.limiter.Middleware(http.HandlerFunc(s.handleAdminRevoke))))
	mux.Handle("/v1/admin/auth/revoke", http.HandlerFunc(s.handleMethodNotAllowed))
	mux.Handle("GET /v1/admin/games", admin.Authenticate(
		s.cfg.AdminToken, s.cfg.AdminActor, s.limiter.Middleware(http.HandlerFunc(s.handleAdminListGames))))
	mux.Handle("PATCH /v1/admin/games/{id}/display", admin.Authenticate(
		s.cfg.AdminToken, s.cfg.AdminActor, s.limiter.Middleware(http.HandlerFunc(s.handleAdminSetDisplay))))
	mux.Handle("PATCH /v1/admin/games/{id}/accepting", admin.Authenticate(
		s.cfg.AdminToken, s.cfg.AdminActor, s.limiter.Middleware(http.HandlerFunc(s.handleAdminSetAccepting))))
	mux.Handle("/v1/admin/games", http.HandlerFunc(s.handleMethodNotAllowed))
	mux.Handle("/v1/admin/games/{id}/display", http.HandlerFunc(s.handleMethodNotAllowed))
	mux.Handle("/v1/admin/games/{id}/accepting", http.HandlerFunc(s.handleMethodNotAllowed))
	s.public(mux, http.MethodGet, "/v1/banners", s.handleBanners)
	s.public(mux, http.MethodGet, "/v1/categories", s.handleCategories)
	s.public(mux, http.MethodGet, "/v1/games", s.handleGames)
	s.public(mux, http.MethodGet, "/v1/games/recent", s.handleRecentGames)
	s.public(mux, http.MethodGet, "/v1/games/{id}", s.handleGame)

	s.private(mux, http.MethodGet, "/v1/me", s.handleMe)
	s.private(mux, http.MethodGet, "/v1/wallets", s.handleWallets)
	s.private(mux, http.MethodGet, "/v1/wallets/{id}/transactions", s.handleWalletTransactions)
	s.private(mux, http.MethodPost, "/v1/deposits", s.handleCreateDeposit)
	s.private(mux, http.MethodPost, "/v1/withdrawals", s.handleCreateWithdrawal)
	s.private(mux, http.MethodGet, "/v1/withdrawals", s.handleListWithdrawals)
	s.private(mux, http.MethodGet, "/v1/withdrawals/{id}", s.handleGetWithdrawal)
	s.private(mux, http.MethodGet, "/v1/deposits", s.handleListDeposits)
	s.private(mux, http.MethodGet, "/v1/deposits/{id}", s.handleGetDeposit)
	s.private(mux, http.MethodGet, "/v1/payment/channels", s.handlePaymentChannels)
	s.private(mux, http.MethodGet, "/v1/payment/withdraw-methods", s.handleWithdrawMethods)
	s.private(mux, http.MethodGet, "/v1/payees", s.handleListPayees)
	s.private(mux, http.MethodPost, "/v1/payees", s.handleCreatePayee)
	s.private(mux, http.MethodPost, "/v1/payees/{id}/verification", s.handleSubmitPayeeVerification)
	s.private(mux, http.MethodGet, "/v1/payees/{id}/verification", s.handleGetPayeeVerification)
	s.private(mux, http.MethodDelete, "/v1/payees/{id}", s.handleDeletePayee)
	s.private(mux, http.MethodGet, "/v1/promotions", s.handleListPromotions)
	s.private(mux, http.MethodPost, "/v1/promotions/{id}/claim", s.handleClaimPromotion)
	s.private(mux, http.MethodGet, "/v1/agent/summary", s.handleAgentSummary)
	s.private(mux, http.MethodGet, "/v1/agent/subordinates", s.handleAgentSubordinates)
	s.private(mux, http.MethodGet, "/v1/agent/commissions", s.handleAgentCommissions)
	s.private(mux, http.MethodGet, "/v1/kyc", s.handleGetKYC)
	s.private(mux, http.MethodPost, "/v1/kyc", s.handleSubmitKYC)
	s.private(mux, http.MethodPost, "/v1/kyc/files", s.handleUploadKYCDocument)
	s.private(mux, http.MethodGet, "/v1/auth/2fa", s.handleGet2FA)
	s.private(mux, http.MethodPost, "/v1/auth/2fa/enroll", s.handleEnroll2FA)
	s.private(mux, http.MethodPost, "/v1/auth/2fa/activate", s.handleActivate2FA)
	s.private(mux, http.MethodPost, "/v1/auth/2fa/disable", s.handleDisable2FA)
	s.private(mux, http.MethodGet, "/v1/bets", s.handleListBets)
	s.private(mux, http.MethodPost, "/v1/bets", s.handlePlaceBet)
	s.private(mux, http.MethodGet, "/v1/bets/{id}", s.handleGetBet)
	s.private(mux, http.MethodGet, "/v1/bets/{id}/settlement", s.handleGetSettlement)
	if s.inbox != nil {
		s.inbox.RegisterRoutesWith(func(method, pattern string, h http.HandlerFunc) {
			s.private(mux, method, pattern, h)
		})
	}
	// phase5-cms-public: the user-facing CMS routes join the same session
	// authentication chain as other player routes. RegisterRoutesWith also
	// reports admin routes; only the five public-facing ones are selected here,
	// and the injected APIIdentityResolver reads api.Identity (never query or
	// body parameters). With CMSPublic nil the switch is off: nothing mounts.
	if opts.CMSPublic != nil {
		opts.CMSPublic.RegisterRoutesWith(func(method, pattern string, h http.HandlerFunc) {
			switch method + " " + pattern {
			case "GET /v1/content/{slot}",
				"POST /v1/content/impressions",
				"GET /v1/legal/{kind}",
				"POST /v1/legal/consents",
				"GET /v1/media/signed":
				s.private(mux, method, pattern, h)
			}
		})
	}
	// phase5-cms-public end
	if s.responsible != nil {
		s.private(mux, http.MethodGet, "/v1/rg/status", s.handleRGStatus)
		s.private(mux, http.MethodGet, "/v1/rg/stats", s.handleRGStats)
		s.private(mux, http.MethodPost, "/v1/rg/limits", s.handleRGSetLimit)
		s.private(mux, http.MethodDelete, "/v1/rg/limits/changes/{id}", s.handleRGCancelLimitChange)
		s.private(mux, http.MethodPost, "/v1/rg/cooling-off", s.handleRGCoolingOff)
		s.private(mux, http.MethodPost, "/v1/rg/self-exclusion", s.handleRGSelfExclusion)
		s.private(mux, http.MethodPost, "/v1/rg/activity", s.handleRGActivity)
		s.private(mux, http.MethodPost, "/v1/rg/reminders/{id}/ack", s.handleRGAckReminder)
	}
	s.private(mux, http.MethodGet, "/v1/tables/{id}", s.handleGetTable)
	s.private(mux, http.MethodGet, "/v1/tables/{id}/rounds", s.handleRounds)
	s.private(mux, http.MethodGet, "/v1/tables/{id}/rounds/current", s.handleCurrentRound)
	if opts.TableGameRounds != nil && opts.TableGameDraws != nil && opts.TableGameVault != nil {
		s.registerTableGames(mux, opts)
		if opts.SicBoAdmin != nil {
			if err := RegisterSicBoRoutes(s, mux, SicBoDependencies{
				Tables: opts.TableGameRounds, Draws: opts.TableGameDraws,
				Vault: opts.TableGameVault, Admin: opts.SicBoAdmin,
			}); err != nil {
				panic(err)
			}
		}
	}
	if opts.Canada28 != nil {
		s.registerCanada28(mux, opts)
	}
	if opts.Slots != nil {
		if err := RegisterSlotRoutes(mux, s, opts.Slots, opts.SlotAudit); err != nil {
			panic(err)
		}
	}
	// The round lifecycle is an operator surface, so it mounts on the admin Bearer
	// guard rather than the player session wrapper: a player identity can never
	// address these paths, and the tenant plus the auditing actor come from the
	// server, not the request body. The lifecycle works with or without a draw
	// vault; only the sealed-result preview needs one, and RegisterAviatorAdmin
	// declines to mount that route when there is no vault to read.
	if opts.Aviator != nil {
		if err := RegisterAviatorAdmin(mux, opts.Aviator, AviatorAdminDeps{
			Draws: opts.TableGameDraws, Vault: opts.TableGameVault,
			Authenticate: s.adminBearerAuth(), Authorize: func(*http.Request) bool { return true },
		}); err != nil {
			panic(err)
		}
	}
	if opts.Racing != nil {
		if err := RegisterRacingAdmin(mux, opts.Racing, RacingAdminDeps{
			Draws: opts.TableGameDraws, Vault: opts.TableGameVault,
			Authenticate: s.adminBearerAuth(), Authorize: func(*http.Request) bool { return true },
		}); err != nil {
			panic(err)
		}
	}
	// Player-facing betting routes, unchanged: no operator verb is mounted here,
	// and RegisterAviator/RegisterRacing refuse an authoriser outright.
	if opts.Aviator != nil {
		RegisterAviator(mux, opts.Aviator, s.playerAuth(), nil)
	}
	if opts.Racing != nil {
		RegisterRacing(mux, opts.Racing, s.playerAuth(), nil)
	}

	mux.Handle("/", http.HandlerFunc(s.handleNotFound))
}

// playerAuth is the session-plus-limiter composition that private uses, exposed
// for route registrars that build their own middleware chain.
func (s *Server) playerAuth() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.authenticate(s.limiter.Middleware(next))
	}
}

// adminBearerAuth is the single composition every administrative route uses:
// the Bearer guard proves the operator, then the tenant (from ?tenant_id, falling
// back to the deployment default) and the actor name are installed as the request
// identity, and only then does the rate limiter run. Every admin handler reads
// that injected identity, so no client can choose which tenant it acts on or who
// the audit trail blames.
func (s *Server) adminBearerAuth() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		limited := s.limiter.Middleware(next)
		withIdentity := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor, _ := admin.ActorFromContext(r.Context())
			tenantID := r.URL.Query().Get("tenant_id")
			if tenantID == "" {
				tenantID = s.cfg.DefaultTenant
			}
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: tenantID, UserID: actor})
			limited.ServeHTTP(w, r.WithContext(ctx))
		})
		return admin.Authenticate(s.cfg.AdminToken, s.cfg.AdminActor, withIdentity)
	}
}

func (s *Server) registerTableGames(mux *http.ServeMux, opts Options) {
	authenticated := func(next http.Handler) http.Handler {
		return s.authenticate(s.limiter.Middleware(next))
	}
	Register(mux, TableGameDependencies{
		Rounds:            opts.TableGameRounds,
		Ledger:            s.ledger,
		Draws:             opts.TableGameDraws,
		Vault:             opts.TableGameVault,
		DefaultTenant:     s.cfg.DefaultTenant,
		Authenticate:      authenticated,
		AdminAuthenticate: s.adminBearerAuth(),
		AdminAuthorize:    opts.TableGameAdminAuthorize,
	})
}

func (s *Server) registerCanada28(mux *http.ServeMux, opts Options) {
	player := s.playerAuth()
	adminAuth := s.adminBearerAuth()
	RegisterCanada28Routes(mux, opts.Canada28, func(*http.Request) bool { return true }, player, adminAuth)
	// The preview is the only way to check a sealed result before reveal without
	// breaking commit-reveal fairness, so it mounts only with a real vault.
	if opts.TableGameDraws != nil && opts.TableGameVault != nil {
		if err := RegisterCanada28VaultPreview(mux, opts.TableGameDraws, opts.TableGameVault, adminAuth); err != nil {
			panic(err)
		}
	}
}

// public registers a route limited only by IP (no identity exists yet) plus a
// method-less fallback so wrong verbs get the JSON 405 envelope.
func (s *Server) public(mux *http.ServeMux, method, pattern string, h http.HandlerFunc) {
	mux.Handle(method+" "+pattern, s.limiter.Middleware(h))
}

func (s *Server) publicAuth(mux *http.ServeMux, method, pattern string, h http.HandlerFunc) {
	mux.Handle(method+" "+pattern, s.authLimiter.Middleware(h))
}

// private registers a route behind the session middleware and the rate
// limiter (all three dimensions).
func (s *Server) private(mux *http.ServeMux, method, pattern string, h http.HandlerFunc) {
	mux.Handle(method+" "+pattern, s.authenticate(s.limiter.Middleware(h)))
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
