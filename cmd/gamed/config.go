package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type duration time.Duration

func (d *duration) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("duration must be a string: %w", err)
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", value, err)
	}
	*d = duration(parsed)
	return nil
}

type schemaConfig struct {
	Game   string `json:"game"`
	Ledger string `json:"ledger"`
}

type tableConfig struct {
	ID            string   `json:"id"`
	GameID        string   `json:"gameId"`
	RoundInterval duration `json:"roundInterval"`
	BettingWindow duration `json:"bettingWindow"`
}

type config struct {
	Version     int           `json:"version"`
	DatabaseURL string        `json:"databaseUrl"`
	Schemas     schemaConfig  `json:"schemas"`
	TenantID    string        `json:"tenantId"`
	Tick        duration      `json:"tick"`
	Tables      []tableConfig `json:"tables"`
}

func loadConfig(getenv func(string) string) (config, error) {
	raw := getenv("SERVICE_CONFIG")
	if strings.TrimSpace(raw) == "" {
		return config{}, errors.New("gamed: SERVICE_CONFIG is required")
	}
	var cfg config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return config{}, fmt.Errorf("gamed: invalid config: %w", err)
	}
	if value := getenv("DATABASE_URL"); value != "" {
		cfg.DatabaseURL = value
	}
	if value := getenv("GAME_SCHEMA"); value != "" {
		cfg.Schemas.Game = value
	}
	if value := getenv("LEDGER_SCHEMA"); value != "" {
		cfg.Schemas.Ledger = value
	}
	if value := getenv("TENANT_ID"); value != "" {
		cfg.TenantID = value
	}
	if value := getenv("TICK"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return config{}, fmt.Errorf("gamed: invalid TICK: %w", err)
		}
		cfg.Tick = duration(parsed)
	}
	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (cfg config) validate() error {
	if cfg.Version != 1 {
		return fmt.Errorf("gamed: unsupported config version %d", cfg.Version)
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		return errors.New("gamed: databaseUrl is required")
	}
	if strings.TrimSpace(cfg.Schemas.Game) == "" || strings.TrimSpace(cfg.Schemas.Ledger) == "" {
		return errors.New("gamed: game and ledger schemas are required")
	}
	if strings.TrimSpace(cfg.TenantID) == "" {
		return errors.New("gamed: tenantId is required")
	}
	if cfg.Tick <= 0 {
		return errors.New("gamed: tick must be positive")
	}
	if len(cfg.Tables) == 0 {
		return errors.New("gamed: at least one table is required")
	}
	seen := make(map[string]bool, len(cfg.Tables))
	for _, table := range cfg.Tables {
		if strings.TrimSpace(table.ID) == "" || strings.TrimSpace(table.GameID) == "" {
			return errors.New("gamed: table id and gameId are required")
		}
		if seen[table.ID] {
			return fmt.Errorf("gamed: duplicate table %q", table.ID)
		}
		seen[table.ID] = true
		if table.RoundInterval <= 0 {
			return fmt.Errorf("gamed: table %s roundInterval must be positive", table.ID)
		}
		if table.BettingWindow <= 0 || table.BettingWindow >= table.RoundInterval {
			return fmt.Errorf("gamed: table %s bettingWindow must be between zero and roundInterval", table.ID)
		}
	}
	return nil
}
