package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

type Config struct {
	BaseURL          string
	TokensFile       string
	Concurrency      int
	Duration         time.Duration
	Scenario         string
	Timeout          time.Duration
	AllowNonLoopback bool
	Tenant           string
	TableID          string
	GameID           string
	Currency         string
	Odds             string
	BetType          string
	Selection        string
	WalletID         string
	AmountMinor      int64
	PollMax          int
	PollInterval     time.Duration
	UsernamePrefix   string
	Password         string
}

func parseConfig(args []string) (Config, error) {
	var cfg Config
	fs := flag.NewFlagSet("loadgen", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.BaseURL, "base-url", "", "target base URL")
	fs.StringVar(&cfg.TokensFile, "tokens-file", "", "file containing one token per line")
	fs.IntVar(&cfg.Concurrency, "concurrency", 10, "concurrent workers")
	fs.DurationVar(&cfg.Duration, "duration", 30*time.Second, "load duration")
	fs.StringVar(&cfg.Scenario, "scenario", "read", "scenario: login, read, or bet")
	fs.DurationVar(&cfg.Timeout, "timeout", 10*time.Second, "HTTP timeout")
	fs.BoolVar(&cfg.AllowNonLoopback, "allow-non-loopback", false, "allow non-loopback targets")
	fs.StringVar(&cfg.Tenant, "tenant", "t1", "tenant ID")
	fs.StringVar(&cfg.TableID, "table-id", "table-load", "table ID")
	fs.StringVar(&cfg.GameID, "game-id", "dice.sicbo", "game ID")
	fs.StringVar(&cfg.Currency, "currency", "CNY", "currency")
	fs.StringVar(&cfg.Odds, "odds", "2.00", "bet odds")
	fs.StringVar(&cfg.BetType, "bet-type", "main.selection", "bet type")
	fs.StringVar(&cfg.Selection, "selection", "big", "bet selection")
	fs.StringVar(&cfg.WalletID, "wallet-id", "", "wallet ID")
	fs.Int64Var(&cfg.AmountMinor, "amount-minor", 100, "bet amount in minor units")
	fs.IntVar(&cfg.PollMax, "poll-max", 10, "maximum settlement polls (0 disables polling)")
	fs.DurationVar(&cfg.PollInterval, "poll-interval", time.Second, "settlement poll interval")
	fs.StringVar(&cfg.UsernamePrefix, "username-prefix", "load", "generated username prefix")
	fs.StringVar(&cfg.Password, "password", "Str0ng!Passw0rd", "account password")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, errors.New("unexpected positional arguments")
	}

	baseURL, err := validateBaseURL(cfg.BaseURL, cfg.AllowNonLoopback)
	if err != nil {
		return Config{}, err
	}
	cfg.BaseURL = baseURL
	if cfg.Concurrency <= 0 {
		return Config{}, errors.New("concurrency must be positive")
	}
	if cfg.Duration <= 0 {
		return Config{}, errors.New("duration must be positive")
	}
	if cfg.Timeout <= 0 {
		return Config{}, errors.New("timeout must be positive")
	}
	switch cfg.Scenario {
	case "login", "read", "bet":
	default:
		return Config{}, fmt.Errorf("invalid scenario %q", cfg.Scenario)
	}
	if cfg.PollMax < 0 {
		return Config{}, errors.New("poll-max must not be negative")
	}
	if cfg.PollInterval <= 0 {
		return Config{}, errors.New("poll-interval must be positive")
	}
	if cfg.AmountMinor <= 0 {
		return Config{}, errors.New("amount-minor must be positive")
	}
	return cfg, nil
}

func validateBaseURL(raw string, allowNonLoopback bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid base URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("base URL must use http or https")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("base URL must be absolute and include a host")
	}
	if u.User != nil {
		return "", errors.New("base URL must not include userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("base URL must not include a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return "", errors.New("base URL must not include a fragment")
	}
	host := strings.ToLower(u.Hostname())
	if !allowNonLoopback && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", fmt.Errorf("base URL host %q is not loopback; use -allow-non-loopback to override", host)
	}
	return strings.TrimSuffix(raw, "/"), nil
}

func loadTokens(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open tokens: %w", err)
	}
	defer f.Close()

	var tokens []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		token := strings.TrimSpace(scanner.Text())
		if token == "" || strings.HasPrefix(token, "#") {
			continue
		}
		tokens = append(tokens, token)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read tokens: %w", err)
	}
	if len(tokens) == 0 {
		return nil, errors.New("tokens file is empty")
	}
	return tokens, nil
}
