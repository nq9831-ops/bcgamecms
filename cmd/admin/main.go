// Command admin serves the authenticated operational administration API.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/deposit"
	"bcgame/internal/ledger"
	"bcgame/internal/recon"
	"bcgame/internal/report"
	"bcgame/internal/responsible"
	"bcgame/internal/risk"
	"bcgame/internal/support"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type schemaConfig struct {
	Deposit     string `json:"deposit"`
	Withdraw    string `json:"withdraw"`
	Recon       string `json:"recon"`
	Ledger      string `json:"ledger"`
	Game        string `json:"game"`
	Auth        string `json:"auth"`
	Report      string `json:"report"`
	Admin       string `json:"admin"`
	Risk        string `json:"risk"`
	Support     string `json:"support"`
	Responsible string `json:"responsible"`
	// CMS and Notify are opt-in. Empty disables the feature; a non-empty value
	// names the schema carrying the CMS content tables / notify inbox tables.
	CMS    string `json:"cms"`
	Notify string `json:"notify"`
}

type serviceConfig struct {
	Version        int          `json:"version"`
	ListenAddress  string       `json:"listenAddress"`
	AdminToken     string       `json:"adminToken"`
	AdminActor     string       `json:"adminActor"`
	DatabaseURL    string       `json:"databaseUrl"`
	PayoutChannels string       `json:"payoutChannels"`
	Schemas        schemaConfig `json:"schemas"`
}

func loadConfig(input io.Reader) (serviceConfig, error) {
	var cfg serviceConfig
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return serviceConfig{}, fmt.Errorf("admin: decode config: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return serviceConfig{}, errors.New("admin: trailing JSON value")
		}
		return serviceConfig{}, fmt.Errorf("admin: trailing JSON: %w", err)
	}
	if cfg.Version != 1 {
		return serviceConfig{}, errors.New("admin: version must equal 1")
	}
	if err := validateListenAddress(cfg.ListenAddress); err != nil {
		return serviceConfig{}, err
	}
	if !validBearerToken(cfg.AdminToken) {
		return serviceConfig{}, errors.New("admin: adminToken must be non-empty printable ASCII without whitespace")
	}
	if cfg.AdminActor == "" {
		cfg.AdminActor = "admin"
	}
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = defaultDatabaseURL
	}
	if strings.TrimSpace(cfg.PayoutChannels) == "" {
		cfg.PayoutChannels = "sandbox"
	}
	cfg.Schemas.applyDefaults()
	if err := cfg.Schemas.validate(); err != nil {
		return serviceConfig{}, err
	}
	applyEnvironment(&cfg)
	if err := cfg.Schemas.validate(); err != nil {
		return serviceConfig{}, err
	}
	if _, err := payoutAdapters(cfg.PayoutChannels); err != nil {
		return serviceConfig{}, err
	}
	return cfg, nil
}

func validBearerToken(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

func validateListenAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		return errors.New("admin: listenAddress must be 127.0.0.1:port")
	}
	number, err := strconv.Atoi(port)
	if err != nil || !decimalDigits(port) || number < 1 || number > 65535 || strings.HasPrefix(port, "0") {
		return errors.New("admin: listenAddress port must be 1..65535 without leading zeros")
	}
	return nil
}

func decimalDigits(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func (s *schemaConfig) applyDefaults() {
	defaults := map[*string]string{
		&s.Deposit: "deposit", &s.Withdraw: "withdraw", &s.Recon: "recon", &s.Ledger: "public",
		&s.Game: "game", &s.Auth: "auth", &s.Report: "report", &s.Admin: "admin", &s.Risk: "risk", &s.Support: "support",
		&s.Responsible: "responsible",
	}
	for target, value := range defaults {
		if *target == "" {
			*target = value
		}
	}
}

func (s schemaConfig) validate() error {
	for name, value := range map[string]string{
		"deposit": s.Deposit, "withdraw": s.Withdraw, "recon": s.Recon, "ledger": s.Ledger,
		"game": s.Game, "auth": s.Auth, "report": s.Report, "admin": s.Admin, "risk": s.Risk, "support": s.Support,
		"responsible": s.Responsible,
	} {
		if len(value) > 63 || !validIdentifier(value) {
			return fmt.Errorf("admin: invalid %s schema", name)
		}
	}
	// Opt-in schemas: validate only when explicitly configured.
	for name, value := range map[string]string{"cms": s.CMS, "notify": s.Notify} {
		if value != "" && (len(value) > 63 || !validIdentifier(value)) {
			return fmt.Errorf("admin: invalid %s schema", name)
		}
	}
	return nil
}

func validIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for i, char := range value {
		if char == '_' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' {
			continue
		}
		if i > 0 && char >= '0' && char <= '9' {
			continue
		}
		return false
	}
	return true
}

func applyEnvironment(cfg *serviceConfig) {
	if value := os.Getenv("ADMIN_DATABASE_URL"); value != "" {
		cfg.DatabaseURL = value
	}
	if value := os.Getenv("ADMIN_PAYOUT_CHANNELS"); value != "" {
		cfg.PayoutChannels = value
	}
	for key, target := range map[string]*string{
		"ADMIN_DEPOSIT_SCHEMA": &cfg.Schemas.Deposit, "ADMIN_WITHDRAW_SCHEMA": &cfg.Schemas.Withdraw,
		"ADMIN_RECON_SCHEMA": &cfg.Schemas.Recon, "ADMIN_LEDGER_SCHEMA": &cfg.Schemas.Ledger,
		"ADMIN_GAME_SCHEMA": &cfg.Schemas.Game, "ADMIN_AUTH_SCHEMA": &cfg.Schemas.Auth, "ADMIN_REPORT_SCHEMA": &cfg.Schemas.Report,
		"ADMIN_ADMIN_SCHEMA": &cfg.Schemas.Admin,
		"ADMIN_RISK_SCHEMA":  &cfg.Schemas.Risk, "ADMIN_SUPPORT_SCHEMA": &cfg.Schemas.Support,
		"ADMIN_RESPONSIBLE_SCHEMA": &cfg.Schemas.Responsible,
		"ADMIN_CMS_SCHEMA":         &cfg.Schemas.CMS, "ADMIN_NOTIFY_SCHEMA": &cfg.Schemas.Notify,
	} {
		if value := os.Getenv(key); value != "" {
			*target = value
		}
	}
}

func authorizedRequestTenant(r *http.Request, fallback string) string {
	if tenantID := admin.EffectiveTenantID(r); tenantID != "" {
		return tenantID
	}
	return strings.TrimSpace(fallback)
}

func newHandler(cfg serviceConfig, pool *pgxpool.Pool) (http.Handler, error) {
	adminStore, err := admin.NewStore(pool, admin.Config{
		DepositSchema: cfg.Schemas.Deposit, WithdrawSchema: cfg.Schemas.Withdraw,
		GameSchema: cfg.Schemas.Game, AuthSchema: cfg.Schemas.Auth, AuditSchema: cfg.Schemas.Report,
		AdminSchema:    cfg.Schemas.Admin,
		BootstrapActor: cfg.AdminActor,
	})
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	responsibleService, responsiblePools, err := newResponsibleService(pool, cfg.Schemas)
	if err != nil {
		return nil, err
	}
	adminStore.WithResponsible(responsibleService)
	riskStore, err := risk.NewStoreWithSchema(pool, cfg.Schemas.Risk)
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	authStore, err := auth.NewStoreWithSchema(pool, cfg.Schemas.Auth)
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	if filesDir := strings.TrimSpace(os.Getenv("KYC_FILES_DIR")); filesDir != "" {
		files, err := auth.NewLocalKYCFileStore(filesDir)
		if err != nil {
			return nil, fmt.Errorf("admin: kyc file storage: %w", err)
		}
		authStore = authStore.WithFileStore(files)
	}
	reportStore, err := report.NewStore(pool, report.Config{
		DepositSchema: cfg.Schemas.Deposit, WithdrawSchema: cfg.Schemas.Withdraw,
		GameSchema: cfg.Schemas.Game, MetricSchema: cfg.Schemas.Report,
	})
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	supportStore, err := support.NewStore(pool, cfg.Schemas.Support)
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	drawVault, err := newDrawVaultHandler(pool, cfg.Schemas.Game, cfg.AdminActor)
	if err != nil {
		return nil, fmt.Errorf("admin: draw vault: %w", err)
	}
	adapters, err := payoutAdapters(cfg.PayoutChannels)
	if err != nil {
		return nil, err
	}
	aggregatePool, err := newAggregatePool(pool, cfg.Schemas)
	if err != nil {
		return nil, err
	}
	depositStore := deposit.NewStore(aggregatePool)
	aggregate := newAdminAggregate(cfg.AdminActor, withdraw.NewStore(aggregatePool), depositStore,
		ledger.NewStore(aggregatePool), recon.NewStore(aggregatePool, depositStore), adapters, aggregatePool)
	supportMux := http.NewServeMux()
	supportStore.RegisterRoutes(supportMux)
	supportHandler := newSupportAuthorizationHandler(pool, cfg.Schemas.Support, supportMux)
	extras := []func(*http.ServeMux){
		reportStore.RegisterRoutes, supportHandler.registerRoutes, adminStore.RegisterKYCRoutes(authStore),
		adminStore.RegisterKYCFilesRoutes(authStore),
		drawVault.registerRoutes,
		(&riskRulesHandler{store: riskStore}).registerRoutes, aggregate.registerRoutes,
	}
	// W55-W59 BOB/CMS domains are opt-in and fail-soft.
	opsRegistrations, err := wireOpsDomains(pool, cfg.Schemas, cfg.AdminActor, nil, aggregatePool)
	if err != nil {
		return nil, err
	}
	extras = append(extras, opsRegistrations...)

	// W60-W65 CS/report domains are opt-in and fail-soft, mounted behind the
	// same admin authorizeRoutes chain. User-facing routes stay off the public
	// gateway per the identity-model ruling in roadmap §22.
	phase3Registrations, err := wirePhase3Domains(pool, cfg.Schemas, cfg.AdminActor, nil)
	if err != nil {
		return nil, err
	}
	extras = append(extras, phase3Registrations...)

	baseHandler := adminStore.NewHandler(cfg.AdminToken, cfg.AdminActor, extras...)
	reconMux := http.NewServeMux()
	aggregate.registerReconDepthRoutes(reconMux, adminStore.Authorize)
	reconHandler := admin.Audit(adminStore, admin.Authenticate(cfg.AdminToken, cfg.AdminActor, reconMux))
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isReconDepthRoute(r) {
			reconHandler.ServeHTTP(w, r)
			return
		}
		baseHandler.ServeHTTP(w, r)
	})
	return &commandHandler{Handler: api.RequestID(withAdminRequestID(dispatch)), aggregatePool: aggregatePool, extraPools: responsiblePools}, nil
}

// newResponsibleService builds the responsible-gambling service from three
// pools pinned to the responsible, game and deposit schemas of the admin
// database connection. The returned pools must be closed with the handler.
func newResponsibleService(pool *pgxpool.Pool, schemas schemaConfig) (*responsible.Service, []*pgxpool.Pool, error) {
	pools := make([]*pgxpool.Pool, 0, 3)
	closePools := func() {
		for _, p := range pools {
			p.Close()
		}
	}
	for _, schema := range []string{schemas.Responsible, schemas.Game, schemas.Deposit} {
		config := pool.Config().Copy()
		config.ConnConfig.RuntimeParams["search_path"] = schema
		p, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			closePools()
			return nil, nil, fmt.Errorf("admin: create responsible pool: %w", err)
		}
		pools = append(pools, p)
	}
	service, err := responsible.NewService(pools[0], pools[1], pools[2], responsible.Config{})
	if err != nil {
		closePools()
		return nil, nil, fmt.Errorf("admin: %w", err)
	}
	return service, pools, nil
}

func main() {
	raw := os.Getenv("SERVICE_CONFIG")
	if raw == "" {
		log.Fatal("admin: SERVICE_CONFIG is required")
	}
	cfg, err := loadConfig(strings.NewReader(raw))
	if err != nil {
		// Configuration errors can contain secrets; never echo them to logs.
		log.Fatal("admin: invalid service config")
	}
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal("admin: create database pool failed")
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		log.Fatal("admin: database ping failed")
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		log.Fatal("admin: initialize handler failed")
	}
	if closer, ok := handler.(io.Closer); ok {
		defer closer.Close()
	}
	server := &http.Server{
		Addr: cfg.ListenAddress, Handler: api.HealthMux(handler, pool.Ping),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	stopSignals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.ListenAndServe() }()
	log.Printf("admin: listening on %s", cfg.ListenAddress)
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("admin: server stopped")
		}
	case <-stopSignals.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Fatal("admin: shutdown failed")
		}
	}
}
