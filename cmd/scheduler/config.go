package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/deposit"
)

type Schemas struct {
	Deposit     string `json:"deposit"`
	Withdraw    string `json:"withdraw"`
	Game        string `json:"game"`
	Promo       string `json:"promo"`
	Notify      string `json:"notify"`
	Recon       string `json:"recon"`
	Ledger      string `json:"ledger"`
	Auth        string `json:"auth"`
	Admin       string `json:"admin"`
	Responsible string `json:"responsible"`
	// Report and Support are opt-in schemas for the W60-W65 phase-3 jobs
	// (report ETL + CS session/ticket sweeps). Empty disables those jobs.
	Report  string `json:"report"`
	Support string `json:"support"`
}

type Services struct {
	DepositURL  string `json:"depositUrl"`
	WithdrawURL string `json:"withdrawUrl"`
	AuthURL     string `json:"authUrl"`
	AdminToken  string `json:"adminToken"`
}

type Intervals struct {
	DepositRetry    time.Duration `json:"depositRetry"`
	SettlementSweep time.Duration `json:"settlementSweep"`
	BetRecovery     time.Duration `json:"betRecovery"`
	SlotRecovery    time.Duration `json:"slotRecovery"`
	RoundAdvance    time.Duration `json:"roundAdvance"`
	NotifyDispatch  time.Duration `json:"notifyDispatch"`
	NotifyFanout    time.Duration `json:"notifyFanout"`
	Integrity       time.Duration `json:"integrity"`
	DepositSweep    time.Duration `json:"depositSweep"`
	PayoutPoll      time.Duration `json:"payoutPoll"`
	KYCExpiry       time.Duration `json:"kycExpiry"`
	KYCGC           time.Duration `json:"kycGC"`
	ChainScan       time.Duration `json:"chainScan"`
}

// ChainConfig configures the read-only USDT scanner. LoadConfig derives the
// contract and scan scope from the shared collection registration.
type ChainConfig struct {
	NodeURL       string        `json:"nodeUrl"`
	APIKey        string        `json:"apiKey"`
	Contract      string        `json:"contract"`
	MaxBlocks     int           `json:"maxBlocks"`
	Timeout       time.Duration `json:"timeout"`
	targetTenants []string
}

type HTTPJobConfig struct {
	Name     string          `json:"name"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Interval time.Duration   `json:"interval"`
	Body     json.RawMessage `json:"body,omitempty"`
	TenantID string          `json:"tenant_id,omitempty"`
}

type Config struct {
	Version     int             `json:"version"`
	DatabaseURL string          `json:"databaseUrl"`
	Schemas     Schemas         `json:"schemas"`
	Services    Services        `json:"services"`
	Intervals   Intervals       `json:"intervals"`
	Tenants     []string        `json:"tenants"`
	HTTPJobs    []HTTPJobConfig `json:"httpJobs"`
	Chain       ChainConfig     `json:"chain"`
}

var schemaIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type rawIntervals struct {
	DepositRetry    string `json:"depositRetry"`
	SettlementSweep string `json:"settlementSweep"`
	BetRecovery     string `json:"betRecovery"`
	SlotRecovery    string `json:"slotRecovery"`
	RoundAdvance    string `json:"roundAdvance"`
	NotifyDispatch  string `json:"notifyDispatch"`
	NotifyFanout    string `json:"notifyFanout"`
	Integrity       string `json:"integrity"`
	DepositSweep    string `json:"depositSweep"`
	PayoutPoll      string `json:"payoutPoll"`
	KYCExpiry       string `json:"kycExpiry"`
	KYCGC           string `json:"kycGC"`
	ChainScan       string `json:"chainScan"`
}

type rawChainConfig struct {
	NodeURL   string `json:"nodeUrl"`
	APIKey    string `json:"apiKey"`
	Contract  string `json:"contract"`
	MaxBlocks int    `json:"maxBlocks"`
	Timeout   string `json:"timeout"`
}

type rawHTTPJob struct {
	Name     string          `json:"name"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Interval string          `json:"interval"`
	Body     json.RawMessage `json:"body"`
	TenantID string          `json:"tenant_id"`
}

type rawConfig struct {
	Version     int            `json:"version"`
	DatabaseURL string         `json:"databaseUrl"`
	Schemas     Schemas        `json:"schemas"`
	Services    Services       `json:"services"`
	Intervals   rawIntervals   `json:"intervals"`
	Tenants     []string       `json:"tenants"`
	HTTPJobs    []rawHTTPJob   `json:"httpJobs"`
	Chain       rawChainConfig `json:"chain"`
}

// LoadConfig reads JSON from SERVICE_CONFIG or a file selected by --config or
// a single positional argument. Environment variables override file values.
func LoadConfig(getenv func(string) string, args []string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	path, err := configPath(args)
	if err != nil {
		return Config{}, err
	}
	var data []byte
	if path != "" {
		data, err = os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("scheduler: read config file: %w", err)
		}
	} else {
		data = []byte(getenv("SERVICE_CONFIG"))
		if strings.TrimSpace(string(data)) == "" {
			return Config{}, fmt.Errorf("scheduler: SERVICE_CONFIG or --config is required")
		}
	}
	env := make(map[string]string)
	for _, key := range []string{
		"SCHEDULER_DATABASE_URL", "SCHEDULER_TENANTS",
		"SCHEDULER_SCHEMA_DEPOSIT", "SCHEDULER_SCHEMA_WITHDRAW", "SCHEDULER_SCHEMA_GAME",
		"SCHEDULER_SCHEMA_NOTIFY", "SCHEDULER_SCHEMA_RECON", "SCHEDULER_SCHEMA_LEDGER", "SCHEDULER_SCHEMA_AUTH",
		"SCHEDULER_SCHEMA_PROMO", "SCHEDULER_SCHEMA_ADMIN", "SCHEDULER_SCHEMA_RESPONSIBLE",
		"SCHEDULER_SCHEMA_REPORT", "SCHEDULER_SCHEMA_SUPPORT",
		"SCHEDULER_DEPOSIT_URL", "SCHEDULER_WITHDRAW_URL", "SCHEDULER_AUTH_URL", "SCHEDULER_ADMIN_TOKEN",
		"SCHEDULER_INTERVAL_DEPOSIT_RETRY", "SCHEDULER_INTERVAL_SETTLEMENT_SWEEP", "SCHEDULER_INTERVAL_BET_RECOVERY", "SCHEDULER_INTERVAL_SLOT_RECOVERY",
		"SCHEDULER_INTERVAL_ROUND_ADVANCE",
		"SCHEDULER_INTERVAL_NOTIFY_DISPATCH", "SCHEDULER_INTERVAL_NOTIFY_FANOUT", "SCHEDULER_INTERVAL_INTEGRITY",
		"SCHEDULER_INTERVAL_DEPOSIT_SWEEP", "SCHEDULER_INTERVAL_PAYOUT_POLL", "SCHEDULER_INTERVAL_KYC_EXPIRY", "SCHEDULER_INTERVAL_KYC_GC",
		"SCHEDULER_INTERVAL_CHAIN_SCAN",
		"SCHEDULER_CHAIN_NODE_URL", "SCHEDULER_CHAIN_API_KEY", "SCHEDULER_CHAIN_CONTRACT",
		"SCHEDULER_CHAIN_MAX_BLOCKS", "SCHEDULER_CHAIN_TIMEOUT", deposit.ChainConfigEnv,
		"SCHEDULER_HTTP_JOBS",
	} {
		if value := getenv(key); value != "" {
			env[key] = value
		}
	}
	return loadConfigFromJSON(data, env)
}

func configPath(args []string) (string, error) {
	switch {
	case len(args) == 0:
		return "", nil
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		return args[0], nil
	case len(args) == 2 && args[0] == "--config" && args[1] != "":
		return args[1], nil
	default:
		return "", fmt.Errorf("scheduler: use --config <path> or a single positional path")
	}
}

func loadConfigFromJSON(data []byte, env map[string]string) (Config, error) {
	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, fmt.Errorf("scheduler: decode config: %w", err)
	}
	if strings.TrimSpace(raw.Schemas.Auth) == "" {
		raw.Schemas.Auth = "auth"
	}
	if strings.TrimSpace(raw.Schemas.Promo) == "" {
		raw.Schemas.Promo = "promo"
	}
	if strings.TrimSpace(raw.Schemas.Responsible) == "" {
		raw.Schemas.Responsible = "responsible"
	}
	intervals, err := parseIntervals(raw.Intervals)
	if err != nil {
		return Config{}, err
	}
	httpJobs, err := parseHTTPJobs(raw.HTTPJobs)
	if err != nil {
		return Config{}, err
	}
	chain, err := parseChainConfig(raw.Chain)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Version: raw.Version, DatabaseURL: raw.DatabaseURL, Schemas: raw.Schemas, Services: raw.Services,
		Intervals: intervals, Tenants: raw.Tenants, HTTPJobs: httpJobs, Chain: chain,
	}
	if err := applyEnv(&cfg, env); err != nil {
		return Config{}, err
	}
	if err := validateConfig(&cfg); err != nil {
		return Config{}, err
	}
	if err := configureChain(&cfg, env[deposit.ChainConfigEnv], raw.Chain.Contract); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func parseIntervals(raw rawIntervals) (Intervals, error) {
	if raw.BetRecovery == "" {
		raw.BetRecovery = "30s"
	}
	if raw.SlotRecovery == "" {
		raw.SlotRecovery = "30s"
	}
	// Round advance drives the shared draw lifecycle (Canada28 today, aviator and
	// racing later), so existing configs without the key must keep working.
	if raw.RoundAdvance == "" {
		raw.RoundAdvance = "10s"
	}
	// TRON produces a block every 3 seconds; a 10-second cadence with a bounded
	// block budget keeps the cursor ahead of the chain without unbounded passes.
	if raw.ChainScan == "" {
		raw.ChainScan = "10s"
	}
	parsed := make(map[string]time.Duration, 13)
	for name, value := range map[string]string{
		"depositRetry": raw.DepositRetry, "settlementSweep": raw.SettlementSweep,
		"betRecovery": raw.BetRecovery, "slotRecovery": raw.SlotRecovery,
		"roundAdvance":   raw.RoundAdvance,
		"notifyDispatch": raw.NotifyDispatch, "notifyFanout": raw.NotifyFanout,
		"integrity": raw.Integrity, "depositSweep": raw.DepositSweep,
		"payoutPoll": raw.PayoutPoll, "kycExpiry": raw.KYCExpiry, "kycGC": raw.KYCGC,
		"chainScan": raw.ChainScan,
	} {
		duration, err := time.ParseDuration(value)
		if err != nil {
			return Intervals{}, fmt.Errorf("scheduler: invalid interval %s", name)
		}
		parsed[name] = duration
	}
	return Intervals{
		DepositRetry: parsed["depositRetry"], SettlementSweep: parsed["settlementSweep"],
		BetRecovery: parsed["betRecovery"], SlotRecovery: parsed["slotRecovery"],
		RoundAdvance:   parsed["roundAdvance"],
		NotifyDispatch: parsed["notifyDispatch"], NotifyFanout: parsed["notifyFanout"],
		Integrity: parsed["integrity"], DepositSweep: parsed["depositSweep"],
		PayoutPoll: parsed["payoutPoll"], KYCExpiry: parsed["kycExpiry"], KYCGC: parsed["kycGC"],
		ChainScan: parsed["chainScan"],
	}, nil
}

// defaultChainMaxBlocks bounds one scan pass; maxChainScanBlocks caps the
// configured budget so a typo cannot turn a pass into an unbounded block walk.
const (
	defaultChainMaxBlocks = 50
	maxChainScanBlocks    = 500
	defaultChainTimeout   = 10 * time.Second
)

func parseChainConfig(raw rawChainConfig) (ChainConfig, error) {
	cfg := ChainConfig{
		NodeURL:   strings.TrimSpace(raw.NodeURL),
		APIKey:    strings.TrimSpace(raw.APIKey),
		Contract:  strings.TrimSpace(raw.Contract),
		MaxBlocks: raw.MaxBlocks,
		Timeout:   defaultChainTimeout,
	}
	if cfg.MaxBlocks == 0 {
		cfg.MaxBlocks = defaultChainMaxBlocks
	}
	if raw.Timeout != "" {
		timeout, err := time.ParseDuration(raw.Timeout)
		if err != nil {
			return ChainConfig{}, fmt.Errorf("scheduler: invalid chain timeout")
		}
		cfg.Timeout = timeout
	}
	return cfg, nil
}

func parseHTTPJobs(raw []rawHTTPJob) ([]HTTPJobConfig, error) {
	if raw == nil {
		return nil, nil
	}
	jobs := make([]HTTPJobConfig, 0, len(raw))
	for index, item := range raw {
		interval, err := time.ParseDuration(item.Interval)
		if err != nil {
			return nil, fmt.Errorf("scheduler: invalid interval for http job %d", index)
		}
		jobs = append(jobs, HTTPJobConfig{
			Name: item.Name, Method: item.Method, URL: item.URL,
			Interval: interval, Body: item.Body, TenantID: item.TenantID,
		})
	}
	return jobs, nil
}

func applyEnv(cfg *Config, env map[string]string) error {
	if value := env["SCHEDULER_DATABASE_URL"]; value != "" {
		cfg.DatabaseURL = value
	}
	for name, dst := range map[string]*string{
		"DEPOSIT": &cfg.Schemas.Deposit, "WITHDRAW": &cfg.Schemas.Withdraw,
		"GAME": &cfg.Schemas.Game, "PROMO": &cfg.Schemas.Promo,
		"NOTIFY": &cfg.Schemas.Notify,
		"RECON":  &cfg.Schemas.Recon, "LEDGER": &cfg.Schemas.Ledger, "AUTH": &cfg.Schemas.Auth,
		"ADMIN": &cfg.Schemas.Admin, "RESPONSIBLE": &cfg.Schemas.Responsible,
		"REPORT": &cfg.Schemas.Report, "SUPPORT": &cfg.Schemas.Support,
	} {
		if value := env["SCHEDULER_SCHEMA_"+name]; value != "" {
			*dst = value
		}
	}
	for name, dst := range map[string]*string{
		"SCHEDULER_DEPOSIT_URL": &cfg.Services.DepositURL, "SCHEDULER_WITHDRAW_URL": &cfg.Services.WithdrawURL,
		"SCHEDULER_AUTH_URL": &cfg.Services.AuthURL, "SCHEDULER_ADMIN_TOKEN": &cfg.Services.AdminToken,
	} {
		if value := env[name]; value != "" {
			*dst = value
		}
	}
	for name, dst := range map[string]*time.Duration{
		"DEPOSIT_RETRY": &cfg.Intervals.DepositRetry, "SETTLEMENT_SWEEP": &cfg.Intervals.SettlementSweep,
		"BET_RECOVERY":    &cfg.Intervals.BetRecovery,
		"SLOT_RECOVERY":   &cfg.Intervals.SlotRecovery,
		"ROUND_ADVANCE":   &cfg.Intervals.RoundAdvance,
		"NOTIFY_DISPATCH": &cfg.Intervals.NotifyDispatch, "NOTIFY_FANOUT": &cfg.Intervals.NotifyFanout,
		"INTEGRITY": &cfg.Intervals.Integrity, "DEPOSIT_SWEEP": &cfg.Intervals.DepositSweep,
		"PAYOUT_POLL": &cfg.Intervals.PayoutPoll, "KYC_EXPIRY": &cfg.Intervals.KYCExpiry, "KYC_GC": &cfg.Intervals.KYCGC,
		"CHAIN_SCAN": &cfg.Intervals.ChainScan,
	} {
		if value := env["SCHEDULER_INTERVAL_"+name]; value != "" {
			duration, err := time.ParseDuration(value)
			if err == nil {
				*dst = duration
			} else {
				*dst = -1
			}
		}
	}
	for name, dst := range map[string]*string{
		"SCHEDULER_CHAIN_NODE_URL": &cfg.Chain.NodeURL, "SCHEDULER_CHAIN_API_KEY": &cfg.Chain.APIKey,
		"SCHEDULER_CHAIN_CONTRACT": &cfg.Chain.Contract,
	} {
		if value := env[name]; value != "" {
			*dst = strings.TrimSpace(value)
		}
	}
	if value := env["SCHEDULER_CHAIN_MAX_BLOCKS"]; value != "" {
		blocks, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("scheduler: invalid SCHEDULER_CHAIN_MAX_BLOCKS")
		}
		cfg.Chain.MaxBlocks = blocks
	}
	if value := env["SCHEDULER_CHAIN_TIMEOUT"]; value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("scheduler: invalid SCHEDULER_CHAIN_TIMEOUT")
		}
		cfg.Chain.Timeout = timeout
	}
	if value := env["SCHEDULER_HTTP_JOBS"]; value != "" {
		var raw []rawHTTPJob
		if err := json.Unmarshal([]byte(value), &raw); err != nil {
			return fmt.Errorf("scheduler: invalid SCHEDULER_HTTP_JOBS")
		}
		jobs, err := parseHTTPJobs(raw)
		if err != nil {
			return err
		}
		cfg.HTTPJobs = jobs
	}
	if value := env["SCHEDULER_TENANTS"]; value != "" {
		cfg.Tenants = strings.Split(value, ",")
	}
	return nil
}

func validateConfig(cfg *Config) error {
	if cfg.Version != 1 {
		return fmt.Errorf("scheduler: version must be 1")
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		return fmt.Errorf("scheduler: databaseUrl is required")
	}
	for name, value := range map[string]string{
		"deposit": cfg.Schemas.Deposit, "withdraw": cfg.Schemas.Withdraw,
		"game": cfg.Schemas.Game, "promo": cfg.Schemas.Promo, "notify": cfg.Schemas.Notify,
		"recon": cfg.Schemas.Recon, "ledger": cfg.Schemas.Ledger, "auth": cfg.Schemas.Auth,
		"responsible": cfg.Schemas.Responsible,
	} {
		if !schemaIdentifier.MatchString(value) {
			return fmt.Errorf("scheduler: invalid schema identifier for %s", name)
		}
	}
	// Admin is opt-in: an empty value disables the W0 approval/export sweeps,
	// a non-empty value must still be a safe identifier.
	if admin := strings.TrimSpace(cfg.Schemas.Admin); admin != "" && !schemaIdentifier.MatchString(admin) {
		return fmt.Errorf("scheduler: invalid schema identifier for admin")
	}
	// Report/Support are opt-in for the W60-W65 phase-3 jobs.
	for name, schema := range map[string]string{
		"report": cfg.Schemas.Report, "support": cfg.Schemas.Support,
	} {
		if value := strings.TrimSpace(schema); value != "" && !schemaIdentifier.MatchString(value) {
			return fmt.Errorf("scheduler: invalid schema identifier for %s", name)
		}
	}
	for name, value := range map[string]time.Duration{
		"depositRetry": cfg.Intervals.DepositRetry, "settlementSweep": cfg.Intervals.SettlementSweep,
		"betRecovery":    cfg.Intervals.BetRecovery,
		"slotRecovery":   cfg.Intervals.SlotRecovery,
		"roundAdvance":   cfg.Intervals.RoundAdvance,
		"notifyDispatch": cfg.Intervals.NotifyDispatch, "notifyFanout": cfg.Intervals.NotifyFanout,
		"integrity": cfg.Intervals.Integrity, "depositSweep": cfg.Intervals.DepositSweep,
		"payoutPoll": cfg.Intervals.PayoutPoll, "kycExpiry": cfg.Intervals.KYCExpiry, "kycGC": cfg.Intervals.KYCGC,
		"chainScan": cfg.Intervals.ChainScan,
	} {
		if value <= 0 {
			return fmt.Errorf("scheduler: interval %s must be positive", name)
		}
	}
	for name, dst := range map[string]*string{
		"depositUrl": &cfg.Services.DepositURL, "withdrawUrl": &cfg.Services.WithdrawURL, "authUrl": &cfg.Services.AuthURL,
	} {
		value, err := normalizeBaseHTTPURL(*dst)
		if err != nil {
			return fmt.Errorf("scheduler: invalid service URL for %s", name)
		}
		*dst = value
	}
	cfg.Services.AdminToken = strings.TrimSpace(cfg.Services.AdminToken)
	for _, char := range cfg.Services.AdminToken {
		if char < 0x20 || char == 0x7f {
			return fmt.Errorf("scheduler: adminToken contains control characters")
		}
	}
	if cfg.Services.AdminToken == "" && (cfg.Services.DepositURL != "" || cfg.Services.WithdrawURL != "" || cfg.Services.AuthURL != "") {
		return fmt.Errorf("scheduler: adminToken is required when internal service URLs are configured")
	}
	seen := make(map[string]struct{}, len(cfg.HTTPJobs))
	for index := range cfg.HTTPJobs {
		job := &cfg.HTTPJobs[index]
		job.Name = strings.TrimSpace(job.Name)
		job.Method = strings.ToUpper(strings.TrimSpace(job.Method))
		job.TenantID = strings.TrimSpace(job.TenantID)
		if job.Name == "" {
			return fmt.Errorf("scheduler: http job %d name is required", index)
		}
		if _, exists := seen[job.Name]; exists {
			return fmt.Errorf("scheduler: duplicate http job name %q", job.Name)
		}
		seen[job.Name] = struct{}{}
		if !validHTTPMethod(job.Method) {
			return fmt.Errorf("scheduler: invalid method for http job %s", job.Name)
		}
		jobURL, err := normalizeHTTPURL(job.URL, false)
		if err != nil {
			return fmt.Errorf("scheduler: invalid URL for http job %s", job.Name)
		}
		job.URL = jobURL
		if job.Interval <= 0 {
			return fmt.Errorf("scheduler: interval for http job %s must be positive", job.Name)
		}
		if len(job.Body) > 0 && !json.Valid(job.Body) {
			return fmt.Errorf("scheduler: invalid body for http job %s", job.Name)
		}
	}
	tenants := make([]string, 0, len(cfg.Tenants))
	tenantSeen := make(map[string]struct{}, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		tenant = strings.TrimSpace(tenant)
		if tenant == "" {
			return fmt.Errorf("scheduler: tenants must be non-empty")
		}
		if _, ok := tenantSeen[tenant]; !ok {
			tenantSeen[tenant] = struct{}{}
			tenants = append(tenants, tenant)
		}
	}
	if len(tenants) == 0 {
		return fmt.Errorf("scheduler: at least one tenant is required")
	}
	cfg.Tenants = tenants
	return nil
}

func configureChain(cfg *Config, raw, legacyJSONContract string) error {
	registrations, err := deposit.ParseChainRegistrations(raw)
	if err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	chain := &cfg.Chain
	if len(registrations) == 0 && (chain.NodeURL != "" || chain.Contract != "" || strings.TrimSpace(legacyJSONContract) != "") {
		return fmt.Errorf("scheduler: %s registration is required for a chain nodeUrl or contract", deposit.ChainConfigEnv)
	}
	if len(registrations) > 0 && chain.NodeURL == "" {
		return fmt.Errorf("scheduler: chain nodeUrl is required with %s", deposit.ChainConfigEnv)
	}
	scheduled := make(map[string]bool, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		scheduled[tenant] = true
	}
	targets := make(map[string]bool)
	for channelID, entry := range registrations {
		if !scheduled[entry.TenantID] {
			return fmt.Errorf("scheduler: chain channel %q tenant %q is not scheduled", channelID, entry.TenantID)
		}
		for _, legacy := range []string{strings.TrimSpace(legacyJSONContract), chain.Contract} {
			if legacy != "" && !strings.EqualFold(legacy, entry.Contract) {
				return fmt.Errorf("scheduler: legacy chain contract conflicts with %s", deposit.ChainConfigEnv)
			}
		}
		targets[entry.TenantID] = true
	}
	for _, tenant := range cfg.Tenants {
		if targets[tenant] {
			chain.targetTenants = append(chain.targetTenants, tenant)
		}
	}
	for _, entry := range registrations {
		chain.Contract = entry.Contract // The shared parser enforces one contract.
		break
	}
	return validateChainConfig(chain)
}

// validateChainConfig normalizes the endpoint and checks the scan budget.
func validateChainConfig(chain *ChainConfig) error {
	chain.NodeURL = strings.TrimSpace(chain.NodeURL)
	chain.APIKey = strings.TrimSpace(chain.APIKey)
	chain.Contract = strings.TrimSpace(chain.Contract)
	if chain.MaxBlocks <= 0 || chain.MaxBlocks > maxChainScanBlocks {
		return fmt.Errorf("scheduler: chain maxBlocks must be in 1..%d", maxChainScanBlocks)
	}
	if chain.Timeout <= 0 {
		return fmt.Errorf("scheduler: chain timeout must be positive")
	}
	if chain.NodeURL == "" {
		return nil
	}
	nodeURL, err := normalizeBaseHTTPURL(chain.NodeURL)
	if err != nil || nodeURL == "" {
		return fmt.Errorf("scheduler: invalid chain nodeUrl")
	}
	chain.NodeURL = nodeURL
	if chain.Contract == "" {
		return fmt.Errorf("scheduler: chain contract is required when nodeUrl is configured")
	}
	return nil
}

func normalizeHTTPURL(value string, trimTrailingSlash bool) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("invalid HTTP URL")
	}
	if trimTrailingSlash {
		value = strings.TrimRight(value, "/")
	}
	return value, nil
}

func normalizeBaseHTTPURL(value string) (string, error) {
	normalized, err := normalizeHTTPURL(value, true)
	if err != nil || normalized == "" {
		return normalized, err
	}
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.User != nil || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Contains(normalized, "#") {
		return "", fmt.Errorf("invalid HTTP base URL")
	}
	return normalized, nil
}

func validHTTPMethod(method string) bool {
	switch method {
	case httpMethodGet, httpMethodPost, httpMethodPut, httpMethodPatch, httpMethodDelete, httpMethodHead, httpMethodOptions:
		return true
	default:
		return false
	}
}

const (
	httpMethodGet     = "GET"
	httpMethodPost    = "POST"
	httpMethodPut     = "PUT"
	httpMethodPatch   = "PATCH"
	httpMethodDelete  = "DELETE"
	httpMethodHead    = "HEAD"
	httpMethodOptions = "OPTIONS"
)
