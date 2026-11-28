package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

type Schemas struct {
	Deposit  string `json:"deposit"`
	Withdraw string `json:"withdraw"`
	Game     string `json:"game"`
	Notify   string `json:"notify"`
	Recon    string `json:"recon"`
	Ledger   string `json:"ledger"`
}

type Intervals struct {
	DepositRetry    time.Duration `json:"depositRetry"`
	SettlementSweep time.Duration `json:"settlementSweep"`
	NotifyDispatch  time.Duration `json:"notifyDispatch"`
	NotifyFanout    time.Duration `json:"notifyFanout"`
	Integrity       time.Duration `json:"integrity"`
}

type Config struct {
	Version     int       `json:"version"`
	DatabaseURL string    `json:"databaseUrl"`
	Schemas     Schemas   `json:"schemas"`
	Intervals   Intervals `json:"intervals"`
	Tenants     []string  `json:"tenants"`
}

var schemaIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type rawIntervals struct {
	DepositRetry    string `json:"depositRetry"`
	SettlementSweep string `json:"settlementSweep"`
	NotifyDispatch  string `json:"notifyDispatch"`
	NotifyFanout    string `json:"notifyFanout"`
	Integrity       string `json:"integrity"`
}

type rawConfig struct {
	Version     int          `json:"version"`
	DatabaseURL string       `json:"databaseUrl"`
	Schemas     Schemas      `json:"schemas"`
	Intervals   rawIntervals `json:"intervals"`
	Tenants     []string     `json:"tenants"`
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
		"SCHEDULER_SCHEMA_NOTIFY", "SCHEDULER_SCHEMA_RECON", "SCHEDULER_SCHEMA_LEDGER",
		"SCHEDULER_INTERVAL_DEPOSIT_RETRY", "SCHEDULER_INTERVAL_SETTLEMENT_SWEEP",
		"SCHEDULER_INTERVAL_NOTIFY_DISPATCH", "SCHEDULER_INTERVAL_NOTIFY_FANOUT", "SCHEDULER_INTERVAL_INTEGRITY",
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
	intervals, err := parseIntervals(raw.Intervals)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Version: raw.Version, DatabaseURL: raw.DatabaseURL, Schemas: raw.Schemas,
		Intervals: intervals, Tenants: raw.Tenants,
	}
	applyEnv(&cfg, env)
	if err := validateConfig(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func parseIntervals(raw rawIntervals) (Intervals, error) {
	parsed := make(map[string]time.Duration, 5)
	for name, value := range map[string]string{
		"depositRetry": raw.DepositRetry, "settlementSweep": raw.SettlementSweep,
		"notifyDispatch": raw.NotifyDispatch, "notifyFanout": raw.NotifyFanout,
		"integrity": raw.Integrity,
	} {
		duration, err := time.ParseDuration(value)
		if err != nil {
			return Intervals{}, fmt.Errorf("scheduler: invalid interval %s", name)
		}
		parsed[name] = duration
	}
	return Intervals{
		DepositRetry: parsed["depositRetry"], SettlementSweep: parsed["settlementSweep"],
		NotifyDispatch: parsed["notifyDispatch"], NotifyFanout: parsed["notifyFanout"],
		Integrity: parsed["integrity"],
	}, nil
}

func applyEnv(cfg *Config, env map[string]string) {
	if value := env["SCHEDULER_DATABASE_URL"]; value != "" {
		cfg.DatabaseURL = value
	}
	for name, dst := range map[string]*string{
		"DEPOSIT": &cfg.Schemas.Deposit, "WITHDRAW": &cfg.Schemas.Withdraw,
		"GAME": &cfg.Schemas.Game, "NOTIFY": &cfg.Schemas.Notify,
		"RECON": &cfg.Schemas.Recon, "LEDGER": &cfg.Schemas.Ledger,
	} {
		if value := env["SCHEDULER_SCHEMA_"+name]; value != "" {
			*dst = value
		}
	}
	for name, dst := range map[string]*time.Duration{
		"DEPOSIT_RETRY": &cfg.Intervals.DepositRetry, "SETTLEMENT_SWEEP": &cfg.Intervals.SettlementSweep,
		"NOTIFY_DISPATCH": &cfg.Intervals.NotifyDispatch, "NOTIFY_FANOUT": &cfg.Intervals.NotifyFanout,
		"INTEGRITY": &cfg.Intervals.Integrity,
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
	if value := env["SCHEDULER_TENANTS"]; value != "" {
		cfg.Tenants = strings.Split(value, ",")
	}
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
		"game": cfg.Schemas.Game, "notify": cfg.Schemas.Notify,
		"recon": cfg.Schemas.Recon, "ledger": cfg.Schemas.Ledger,
	} {
		if !schemaIdentifier.MatchString(value) {
			return fmt.Errorf("scheduler: invalid schema identifier for %s", name)
		}
	}
	for name, value := range map[string]time.Duration{
		"depositRetry": cfg.Intervals.DepositRetry, "settlementSweep": cfg.Intervals.SettlementSweep,
		"notifyDispatch": cfg.Intervals.NotifyDispatch, "notifyFanout": cfg.Intervals.NotifyFanout,
		"integrity": cfg.Intervals.Integrity,
	} {
		if value <= 0 {
			return fmt.Errorf("scheduler: interval %s must be positive", name)
		}
	}
	tenants := make([]string, 0, len(cfg.Tenants))
	seen := make(map[string]struct{}, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		tenant = strings.TrimSpace(tenant)
		if tenant == "" {
			return fmt.Errorf("scheduler: tenants must be non-empty")
		}
		if _, ok := seen[tenant]; ok {
			return fmt.Errorf("scheduler: duplicate tenant %q", tenant)
		}
		seen[tenant] = struct{}{}
		tenants = append(tenants, tenant)
	}
	if len(tenants) == 0 {
		return fmt.Errorf("scheduler: at least one tenant is required")
	}
	cfg.Tenants = tenants
	return nil
}
