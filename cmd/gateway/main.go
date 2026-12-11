// Command gateway serves the unified /v1 API for every domain store.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/agent"
	"bcgame/internal/auth"
	"bcgame/internal/aviator"
	"bcgame/internal/canada28"
	"bcgame/internal/compliance"
	"bcgame/internal/config"
	"bcgame/internal/cryptox"
	"bcgame/internal/deposit"
	"bcgame/internal/draw"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/gamewallet"
	"bcgame/internal/gateway"
	"bcgame/internal/history"
	"bcgame/internal/ledger"
	"bcgame/internal/lobby"
	"bcgame/internal/notify"
	"bcgame/internal/plugin"
	"bcgame/internal/promo"
	"bcgame/internal/racing"
	"bcgame/internal/responsible"
	"bcgame/internal/risk"
	"bcgame/internal/slot"
	"bcgame/internal/tablegame"
	"bcgame/internal/vip"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultAuthDSN        = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth"
	defaultLedgerDSN      = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	defaultDepositDSN     = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"
	defaultWithdrawDSN    = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw"
	defaultGameDSN        = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=game"
	defaultPromoDSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo"
	defaultLobbyDSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=lobby"
	defaultAgentDSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=agent,game"
	defaultVIPDSN         = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=vip"
	defaultRiskDSN        = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=risk"
	defaultNotifyDSN      = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=notify"
	defaultResponsibleDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=responsible"

	shutdownTimeout = 10 * time.Second
)

// databasesFromEnv resolves every domain DSN, falling back to the local test
// database so a fresh checkout runs with no environment at all.
func databasesFromEnv(getenv func(string) string) map[string]string {
	return map[string]string{
		"auth":        envOr(getenv, "AUTH_DATABASE_URL", defaultAuthDSN),
		"ledger":      envOr(getenv, "LEDGER_DATABASE_URL", defaultLedgerDSN),
		"deposit":     envOr(getenv, "DEPOSIT_DATABASE_URL", defaultDepositDSN),
		"withdraw":    envOr(getenv, "WITHDRAW_DATABASE_URL", defaultWithdrawDSN),
		"game":        envOr(getenv, "GAME_DATABASE_URL", defaultGameDSN),
		"promo":       envOr(getenv, "PROMO_DATABASE_URL", defaultPromoDSN),
		"lobby":       envOr(getenv, "LOBBY_DATABASE_URL", defaultLobbyDSN),
		"agent":       envOr(getenv, "AGENT_DATABASE_URL", defaultAgentDSN),
		"vip":         envOr(getenv, "VIP_DATABASE_URL", defaultVIPDSN),
		"risk":        envOr(getenv, "RISK_DATABASE_URL", defaultRiskDSN),
		"notify":      envOr(getenv, "NOTIFY_DATABASE_URL", defaultNotifyDSN),
		"responsible": envOr(getenv, "RESPONSIBLE_DATABASE_URL", defaultResponsibleDSN),
	}
}

func envOr(getenv func(string) string, key, fallback string) string {
	if value := getenv(key); value != "" {
		return value
	}
	return fallback
}

// gameCatalogSchema keeps the catalog in the same schema as the game tables.
// The game pool's configured search_path is the single source of truth.
func gameCatalogSchema(pool *pgxpool.Pool) (string, error) {
	if pool == nil {
		return "", errors.New("gateway: game pool is required for game catalog")
	}
	searchPath := strings.TrimSpace(pool.Config().ConnConfig.RuntimeParams["search_path"])
	if searchPath == "" {
		return "", errors.New("gateway: game pool search_path is required for game catalog")
	}
	schema, _, _ := strings.Cut(searchPath, ",")
	schema = strings.TrimSpace(schema)
	if schema == "" {
		return "", errors.New("gateway: game pool search_path has no game schema")
	}
	return schema, nil
}

// gatewayConfigFromEnv layers environment overrides over the L1 defaults from
// 06 (no hardcoded deployment values beyond the code defaults).
func gatewayConfigFromEnv(getenv func(string) string) (gateway.Config, error) {
	cfg := gateway.DefaultConfig()
	if tenant := getenv("GATEWAY_DEFAULT_TENANT"); tenant != "" {
		cfg.DefaultTenant = tenant
	}
	if currency := getenv("GATEWAY_DEFAULT_CURRENCY"); currency != "" {
		cfg.DefaultCurrency = currency
	}
	if raw := strings.TrimSpace(getenv("WITHDRAW_STEP_UP_THRESHOLD_MINOR")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			return gateway.Config{}, errors.New("gateway: WITHDRAW_STEP_UP_THRESHOLD_MINOR must be a non-negative integer")
		}
		cfg.WithdrawStepUpThresholdMinor = value
	}
	for _, item := range []struct {
		key  string
		dst  *time.Duration
		name string
	}{
		{"CHAIN_READY_SCAN_MAX_AGE", &cfg.ChainReadyScanMaxAge, "chain scan"},
		{"CHAIN_READY_SWEEP_MAX_AGE", &cfg.ChainReadySweepMaxAge, "chain sweep"},
	} {
		if raw := strings.TrimSpace(getenv(item.key)); raw != "" {
			value, err := time.ParseDuration(raw)
			if err != nil || value <= 0 {
				return gateway.Config{}, fmt.Errorf("gateway: %s must be a positive Go duration (e.g. 10m)", item.key)
			}
			*item.dst = value
		}
	}
	limits, err := gateway.RateLimitsFromEnv(getenv)
	if err != nil {
		return gateway.Config{}, err
	}
	cfg.RateLimits = limits
	if raw := getenv("GATEWAY_AUTH_RATE_PER_SECOND"); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return gateway.Config{}, fmt.Errorf("gateway: GATEWAY_AUTH_RATE_PER_SECOND: %w", err)
		}
		cfg.AuthRateLimit.RatePerSecond = value
	}
	if raw := getenv("GATEWAY_AUTH_RATE_BURST"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return gateway.Config{}, fmt.Errorf("gateway: GATEWAY_AUTH_RATE_BURST: %w", err)
		}
		cfg.AuthRateLimit.Burst = value
	}
	if cfg.AuthRateLimit.RatePerSecond <= 0 || cfg.AuthRateLimit.Burst < 1 {
		return gateway.Config{}, errors.New("gateway: auth rate limit must have a positive rate and burst")
	}
	cfg.AdminToken = strings.TrimSpace(getenv("ADMIN_TOKEN"))
	if actor := strings.TrimSpace(getenv("ADMIN_ACTOR")); actor != "" {
		cfg.AdminActor = actor
	}
	return cfg, nil
}

// loadServiceConfig reads the frozen service config (version + listenAddress).
func loadServiceConfig(getenv func(string) string) (config.Config, error) {
	path := envOr(getenv, "CONFIG_FILE", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return config.Config{}, fmt.Errorf("gateway: read config: %w", err)
	}
	cfg, err := config.Load(bytes.NewReader(data))
	if err != nil {
		return config.Config{}, fmt.Errorf("gateway: invalid config: %w", err)
	}
	return cfg, nil
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// run serves until ctx is cancelled, then drains connections with a bounded
// grace period.
func run(ctx context.Context, srv *http.Server, ln net.Listener, logger *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	logger.Info("gateway: shutting down", "timeout", shutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("gateway: shutdown: %w", err)
	}
	return <-errCh
}

func complianceConfigFromEnv(getenv func(string) string) (compliance.Config, error) {
	var cfg compliance.Config
	production := strings.EqualFold(strings.TrimSpace(getenv("APP_ENV")), "production")
	for _, item := range []struct {
		key string
		dst *int64
	}{
		{"COMPLIANCE_MAX_PER_TX_MINOR", &cfg.MaxPerTxMinor},
		{"COMPLIANCE_MAX_DAILY_MINOR", &cfg.MaxDailyMinor},
	} {
		if raw := strings.TrimSpace(getenv(item.key)); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				return compliance.Config{}, fmt.Errorf("gateway: %s must be a non-negative integer", item.key)
			}
			*item.dst = value
		}
	}
	for _, item := range []struct {
		key string
		dst *int
	}{
		{"COMPLIANCE_MAX_PER_WINDOW", &cfg.MaxPerWindow},
	} {
		if raw := strings.TrimSpace(getenv(item.key)); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 0 {
				return compliance.Config{}, fmt.Errorf("gateway: %s must be a non-negative integer", item.key)
			}
			*item.dst = value
		}
	}
	if raw := strings.TrimSpace(getenv("COMPLIANCE_MIN_KYC_LEVEL")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || value > 3 {
			return compliance.Config{}, errors.New("gateway: COMPLIANCE_MIN_KYC_LEVEL must be in 0..3")
		}
		cfg.MinKYCLevel = int16(value)
	}
	if raw := strings.TrimSpace(getenv("COMPLIANCE_REQUIRE_2FA")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return compliance.Config{}, fmt.Errorf("gateway: COMPLIANCE_REQUIRE_2FA must be a boolean")
		}
		cfg.Require2FA = value
	}
	if production && (cfg.MaxPerTxMinor <= 0 || cfg.MaxDailyMinor <= 0) {
		return compliance.Config{}, errors.New("gateway: production requires COMPLIANCE_MAX_PER_TX_MINOR and COMPLIANCE_MAX_DAILY_MINOR")
	}
	return cfg, nil
}

// responsibleConfigFromEnv reuses the responsible ConfigFromEnv parsing and
// validation, then applies the startup production guard: a production gateway
// must ship help resources so reminders can point players at support.
func responsibleConfigFromEnv(getenv func(string) string) (responsible.Config, error) {
	cfg, err := responsible.ConfigFromEnv(getenv)
	if err != nil {
		return responsible.Config{}, fmt.Errorf("gateway: %w", err)
	}
	production := strings.EqualFold(strings.TrimSpace(getenv("APP_ENV")), "production")
	if production && len(cfg.HelpResources) == 0 {
		return responsible.Config{}, errors.New("gateway: production requires RG_HELP_RESOURCES")
	}
	return cfg, nil
}

// buildGateway assembles every domain store and the unified HTTP server. The
// deposit→promo and bet→promo hooks and the responsible-gambling policy gates
// live here so every deployment gets them; the returned stores let tests drive
// the hooks through the same closures.
func buildGateway(cfg gateway.Config, logger *slog.Logger, pools map[string]*pgxpool.Pool) (gw *gateway.Server, depositStore *deposit.Store, gameStore *game.Store, err error) {
	chainRegistrations, err := deposit.ParseChainRegistrations(os.Getenv(deposit.ChainConfigEnv))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: %w", err)
	}
	for _, name := range []string{"auth", "ledger", "deposit", "withdraw", "game", "promo", "lobby", "agent", "vip", "risk", "notify", "responsible"} {
		if pools[name] == nil {
			return nil, nil, nil, fmt.Errorf("gateway: %s pool is required", name)
		}
	}
	rgCfg, err := responsibleConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	responsibleService, err := responsible.NewService(pools["responsible"], pools["game"], pools["deposit"], rgCfg)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: responsible service: %w", err)
	}
	lg := ledger.NewStore(pools["ledger"])
	promoStore := promo.NewStore(pools["promo"]).WithClaimPolicy(responsibleService)
	authStore := auth.NewStore(pools["auth"])
	if filesDir := os.Getenv("KYC_FILES_DIR"); filesDir != "" {
		configured, err := auth.NewStoreWithFiles(pools["auth"], filesDir)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("gateway: kyc files: %w", err)
		}
		authStore = configured
	}
	indexKey, err := gatewayKYCIndexKey(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	authStore = authStore.WithKYCIndexKey(indexKey)
	var keys *cryptox.Keyring
	if os.Getenv(cryptox.DefaultKeysEnv) != "" {
		configured, err := cryptox.NewFromEnv(cryptox.DefaultKeysEnv)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("gateway: pii keyring: %w", err)
		}
		keys = configured
		authStore = authStore.WithKeyring(keys)
	}
	authService := auth.NewService(authStore)
	if keys != nil {
		authService = auth.NewServiceWithKeyring(authStore, keys)
	}
	// phase5-consent-hook
	closeConsent, err := attachRegistrationConsent(authService, os.Getenv, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		if err != nil {
			closeConsent()
		}
	}()
	if len(indexKey) > 0 {
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := authService.EnsureKYCIndexKey(checkCtx); err != nil {
			return nil, nil, nil, fmt.Errorf("gateway: verify kyc index key: %w", err)
		}
	}
	depositStore = deposit.NewStoreWithHooks(pools["deposit"], deposit.Hooks{
		Credited: func(ctx context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error {
			_, err := promoStore.EvaluateDeposit(ctx, lg, tenantID, userID, currency, creditMinor, orderID)
			return err
		},
	}).WithCreatePolicy(responsibleService)
	registry := plugin.NewRegistry()
	if err := registry.RegisterNative(plugin.NewDiceNative()); err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: register native games: %w", err)
	}
	catalogSchema, err := gameCatalogSchema(pools["game"])
	if err != nil {
		return nil, nil, nil, err
	}
	catalogStore, err := gamecatalog.NewStore(pools["game"], gamecatalog.Config{
		Schema: catalogSchema,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: game catalog: %w", err)
	}
	gameStore = game.NewStoreWithHooks(pools["game"], catalogStore, game.Hooks{
		BetSettled: func(ctx context.Context, tenantID, userID, betID, currency string, stakeMinor int64) error {
			_, err := promoStore.AccrueTurnover(ctx, lg, tenantID, userID, betID, stakeMinor)
			return err
		},
	}).WithBetValidators(registry.NativeBetValidators()).WithBetPolicy(responsibleService)
	callbackSecrets, err := deposit.ParseCallbackSecrets(os.Getenv("DEPOSIT_CALLBACK_SECRETS"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: callback secrets: %w", err)
	}
	callbackVerifier, err := deposit.NewCallbackVerifier(callbackSecrets)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: callback verifier: %w", err)
	}
	complianceCfg, err := complianceConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, nil, nil, err
	}
	drawStore, err := draw.NewStore(pools["game"], catalogSchema)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: draw store: %w", err)
	}
	vault, err := draw.NewVault(drawStore, draw.VaultConfig{PasswordHash: strings.TrimSpace(os.Getenv("DRAW_VAULT_PASSWORD"))})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: draw vault: %w", err)
	}
	schemaName := func(name string) string {
		return pools[name].Config().ConnConfig.RuntimeParams["search_path"]
	}
	inbox, err := notify.NewInbox(pools["notify"], schemaName("notify"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: inbox: %w", err)
	}
	adminStore, err := admin.NewStore(pools["game"], admin.Config{
		DepositSchema: schemaName("deposit"), WithdrawSchema: schemaName("withdraw"),
		GameSchema: catalogSchema, AuthSchema: schemaName("auth"), AuditSchema: schemaName("auth"),
		BootstrapActor: cfg.AdminActor,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: admin store: %w", err)
	}
	// The RG bet gate runs inside gameStore.PlaceBet, which every canada28 bet
	// delegates to; injecting the policy here as well would check each bet twice.
	canada28Service := canada28.NewService(pools["game"], gameStore, lg)
	slotsService := slot.NewService(pools["game"], gameStore, lg)
	defer func() {
		if err != nil {
			canada28Service.Close()
			slotsService.Close()
		}
	}()
	gameWallet := gamewallet.NewLedgerWallet(lg)
	aviatorService, err := aviator.NewService(pools["game"], drawStore, gameWallet, aviator.WithGameCatalog(catalogStore), aviator.WithBetPolicy(responsibleService))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: aviator service: %w", err)
	}
	racingService, err := racing.NewService(pools["game"], gameWallet, racing.WithGameCatalog(catalogStore), racing.WithBetPolicy(responsibleService))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("gateway: racing service: %w", err)
	}
	// phase5-cms-public: opt-in user-facing CMS routes on the authenticated
	// chain; closers also owns any derived CMS schema pool.
	// phase5-consent-hook: closeConsent is appended so the opt-in consent
	// checker is released on shutdown alongside the other closers.
	closers := []func(){canada28Service.Close, slotsService.Close, closeConsent}
	publicCMS := newPublicCMSStore(os.Getenv, pools["game"], logger, &closers) // phase5-cms-public
	gw, err = gateway.NewServer(gateway.Options{
		Config:             cfg,
		Logger:             logger,
		Auth:               authService,
		AuthStore:          authStore,
		Ledger:             lg,
		Deposit:            depositStore,
		ChainRegistrations: chainRegistrations,
		Withdraw:           withdraw.NewStore(pools["withdraw"]),
		Game:               gameStore,
		GameCatalog:        catalogStore,
		TableGameRounds:    tablegame.NewStore(pools["game"], tablegame.WithGameCatalog(catalogStore), tablegame.WithBetPolicy(responsibleService)),
		TableGameDraws:     drawStore,
		TableGameVault:     vault,
		SicBoAdmin:         adminStore,
		Canada28:           canada28Service,
		Slots:              slotsService,
		SlotAudit:          adminStore,
		Aviator:            aviatorService,
		Racing:             racingService,
		Lobby:              lobby.NewStore(pools["lobby"]),
		History:            history.NewStore(pools["ledger"], pools["deposit"], pools["withdraw"]),
		Promo:              promoStore,
		Agent:              agent.NewStoreWithBets(pools["agent"], pools["game"], cfg.DefaultTenant, agent.NewBetSource(pools["game"])),
		VIP:                vip.NewStoreWithBets(pools["vip"], pools["game"], cfg.DefaultTenant),
		Compliance: compliance.NewService(pools["withdraw"], complianceCfg, compliance.Sources{
			KYC: authService, TwoFA: authStore, Wagering: promoStore, Risk: risk.NewStore(pools["risk"]),
		}),
		Responsible:      responsibleService,
		Inbox:            inbox,
		CMSPublic:        publicCMS, // phase5-cms-public
		CallbackVerifier: callbackVerifier,
		Sessions:         gateway.NewSessionStore(pools["auth"]),
		Users:            gateway.NewUserStore(pools["auth"]),
		Wallets:          gateway.NewWalletStore(pools["ledger"]),
		Rounds:           gateway.NewRoundStore(pools["game"]),
		Bets:             gateway.NewBetStore(pools["game"]),
		Payees:           gateway.NewWithdrawalStore(pools["withdraw"]),
		Ready: []gateway.Pinger{
			pools["auth"], pools["ledger"], pools["deposit"], pools["withdraw"], pools["game"],
			pools["promo"], pools["lobby"], pools["agent"], pools["vip"], pools["risk"], pools["notify"], pools["responsible"],
		},
		// phase5-cms-public + phase5-consent-hook: unified closer list owns the
		// game services, consent checker, and any derived CMS schema pool.
		Closers: closers,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return gw, depositStore, gameStore, nil
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	getenv := os.Getenv

	serviceCfg, err := loadServiceConfig(getenv)
	if err != nil {
		log.Fatalf("%v", err)
	}
	gwCfg, err := gatewayConfigFromEnv(getenv)
	if err != nil {
		log.Fatalf("gateway: rate limit config: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pools := make(map[string]*pgxpool.Pool, 11)
	for name, dsn := range databasesFromEnv(getenv) {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			log.Fatalf("gateway: connect %s: %v", name, err)
		}
		defer pool.Close()
		pools[name] = pool
	}

	gw, _, _, err := buildGateway(gwCfg, logger, pools)
	if err != nil {
		log.Fatalf("gateway: assemble: %v", err)
	}
	defer gw.Close()

	ln, err := net.Listen("tcp", serviceCfg.ListenAddress)
	if err != nil {
		log.Fatalf("gateway: listen on %s: %v", serviceCfg.ListenAddress, err)
	}
	logger.Info("gateway: listening", "address", ln.Addr().String())
	if err := run(ctx, newHTTPServer(serviceCfg.ListenAddress, gw.Handler()), ln, logger); err != nil {
		log.Fatalf("gateway: serve: %v", err)
	}
}
