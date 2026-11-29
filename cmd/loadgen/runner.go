package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	maxResponseBodyBytes = 1 << 20
	workerFailureBackoff = 10 * time.Millisecond
)

type loadGenerator struct {
	cfg    Config
	client *http.Client
	stats  *Stats
	tokens []string
}

func newLoadGenerator(cfg Config) (*loadGenerator, error) {
	validated, err := validateLoadGeneratorConfig(cfg)
	if err != nil {
		return nil, err
	}
	cfg = validated

	var tokens []string
	if cfg.Scenario == "read" || cfg.Scenario == "bet" {
		tokens, err = loadTokens(cfg.TokensFile)
		if err != nil {
			return nil, err
		}
	}

	return &loadGenerator{
		cfg: cfg,
		client: &http.Client{
			Timeout: cfg.Timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		stats:  newStats(),
		tokens: tokens,
	}, nil
}

func validateLoadGeneratorConfig(cfg Config) (Config, error) {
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
	if cfg.Scenario == "login" || cfg.UsernamePrefix != "" {
		if err := validateUsernamePrefix(cfg.UsernamePrefix); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

func (g *loadGenerator) Run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, g.cfg.Duration)
	defer cancel()

	var workers sync.WaitGroup
	var firstErr error
	var firstErrMu sync.Mutex
	workers.Add(g.cfg.Concurrency)
	for workerID := 0; workerID < g.cfg.Concurrency; workerID++ {
		go func(id int) {
			defer workers.Done()
			if err := g.runWorker(ctx, id); err != nil {
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				firstErrMu.Unlock()
			}
		}(workerID)
	}
	workers.Wait()
	return firstErr
}

func (g *loadGenerator) runWorker(ctx context.Context, workerID int) error {
	token := g.tokenForWorker(workerID)
	var firstErr error
	for iteration := 0; ctx.Err() == nil; iteration++ {
		var err error
		switch g.cfg.Scenario {
		case "login":
			err = g.runLoginOnce(ctx, workerID, iteration)
		case "read":
			err = g.runReadOnceWithToken(ctx, token)
		case "bet":
			err = g.runBetOnceWithToken(ctx, token, workerID, iteration)
		}
		if err == nil {
			g.stats.iteration()
			continue
		}
		canceledByRun := ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
		if !canceledByRun && firstErr == nil {
			firstErr = err
		}
		timer := time.NewTimer(workerFailureBackoff)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return firstErr
		case <-timer.C:
		}
	}
	return firstErr
}

func (g *loadGenerator) do(ctx context.Context, method, path string, body any, token string, headers map[string]string) (int, []byte, error) {
	var requestBody io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			requestErr := fmt.Errorf("encode request body: %w", err)
			g.stats.observe(0, 0, requestErr)
			return 0, nil, requestErr
		}
		requestBody = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, g.cfg.BaseURL+path, requestBody)
	if err != nil {
		requestErr := fmt.Errorf("create request: %w", err)
		g.stats.observe(0, 0, requestErr)
		return 0, nil, requestErr
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	started := time.Now()
	resp, err := g.client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		requestErr := fmt.Errorf("%s %s: %w", method, path, err)
		g.stats.observe(0, time.Since(started), requestErr)
		return 0, nil, requestErr
	}
	defer resp.Body.Close()

	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	g.stats.observe(resp.StatusCode, time.Since(started), readErr)
	return resp.StatusCode, responseBody, readErr
}

func (g *loadGenerator) tokenForWorker(workerID int) string {
	if len(g.tokens) == 0 {
		return ""
	}
	return g.tokens[workerID%len(g.tokens)]
}
