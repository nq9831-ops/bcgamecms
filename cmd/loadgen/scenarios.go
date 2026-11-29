package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var usernamePrefixPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,19}$`)

var (
	usernameRunID       = uint64(time.Now().UnixNano())
	usernameSequence    atomic.Uint64
	idempotencySequence atomic.Uint64
)

type loadgenCredentials struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func validateUsernamePrefix(prefix string) error {
	if !usernamePrefixPattern.MatchString(prefix) {
		return errors.New("username prefix must be 1-20 chars, start with a letter, use [A-Za-z0-9_]")
	}
	return nil
}

func (g *loadGenerator) usernameForWorker(workerID, iteration int) string {
	sequence := usernameRunID + usernameSequence.Add(1)
	workerHash := fnv.New64a()
	_, _ = fmt.Fprintf(workerHash, "%d:%d", workerID, iteration)
	workerSuffix := strconv.FormatUint(workerHash.Sum64(), 36)
	if len(workerSuffix) > 4 {
		workerSuffix = workerSuffix[:4]
	}
	if len(workerSuffix) < 4 {
		workerSuffix = strings.Repeat("0", 4-len(workerSuffix)) + workerSuffix
	}
	suffix := strconv.FormatUint(sequence, 36) + "w" + workerSuffix

	maxPrefixLength := 20 - len(suffix) - 1
	prefix := g.cfg.UsernamePrefix
	if len(prefix) > maxPrefixLength {
		prefix = prefix[:maxPrefixLength]
	}
	return prefix + "_" + suffix
}

func (g *loadGenerator) runLoginOnce(ctx context.Context, workerID, iteration int) error {
	credentials := loadgenCredentials{
		TenantID: g.cfg.Tenant,
		Username: g.usernameForWorker(workerID, iteration),
		Password: g.cfg.Password,
	}
	if _, err := g.doExpectStatus(ctx, http.MethodPost, "/v1/auth/register", credentials, "", nil, http.StatusCreated); err != nil {
		return err
	}

	loginBody, err := g.doExpectStatus(ctx, http.MethodPost, "/v1/auth/login", credentials, "", nil, http.StatusOK)
	if err != nil {
		return err
	}
	var loginResponse struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loginBody, &loginResponse); err != nil {
		return fmt.Errorf("decode login response: %w", err)
	}
	if loginResponse.Data.AccessToken == "" {
		return errors.New("login response missing access_token")
	}

	_, err = g.doExpectStatus(ctx, http.MethodGet, "/v1/me", nil, loginResponse.Data.AccessToken, nil, http.StatusOK)
	return err
}

func (g *loadGenerator) runReadOnce(ctx context.Context, workerID int) error {
	return g.runReadOnceWithToken(ctx, g.tokenForWorker(workerID))
}

func (g *loadGenerator) runReadOnceWithToken(ctx context.Context, token string) error {
	paths := []string{
		"/v1/me",
		"/v1/wallets",
		"/v1/deposits?limit=20",
		"/v1/withdrawals?limit=20",
		"/v1/bets?limit=20",
	}
	if g.cfg.WalletID != "" {
		paths = append(paths, "/v1/wallets/"+url.PathEscape(g.cfg.WalletID)+"/transactions?limit=20")
	}
	for _, path := range paths {
		if _, err := g.doExpectStatus(ctx, http.MethodGet, path, nil, token, nil, http.StatusOK); err != nil {
			return err
		}
	}
	return nil
}

func (g *loadGenerator) runBetOnce(ctx context.Context, workerID, iteration int) error {
	return g.runBetOnceWithToken(ctx, g.tokenForWorker(workerID), workerID, iteration)
}

func (g *loadGenerator) runBetOnceWithToken(ctx context.Context, token string, workerID, iteration int) error {
	roundPath := "/v1/tables/" + url.PathEscape(g.cfg.TableID) + "/rounds/current"
	roundBody, err := g.doExpectStatus(ctx, http.MethodGet, roundPath, nil, token, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var roundResponse struct {
		Data struct {
			ID         string `json:"id"`
			StatusText string `json:"status_text"`
		} `json:"data"`
	}
	if err := json.Unmarshal(roundBody, &roundResponse); err != nil {
		return fmt.Errorf("decode current round response: %w", err)
	}
	if roundResponse.Data.StatusText != "OPEN" {
		return fmt.Errorf("current round status is %q, want OPEN", roundResponse.Data.StatusText)
	}
	if roundResponse.Data.ID == "" {
		return errors.New("current round response missing id")
	}

	betBody := map[string]any{
		"round_id":     roundResponse.Data.ID,
		"game_id":      g.cfg.GameID,
		"table_id":     g.cfg.TableID,
		"bet_type":     g.cfg.BetType,
		"selection":    g.cfg.Selection,
		"amount_minor": g.cfg.AmountMinor,
		"currency":     g.cfg.Currency,
		"odds":         g.cfg.Odds,
	}
	idempotencyKey := fmt.Sprintf("loadgen-%d-%d-%d-%d", time.Now().UnixNano(), workerID, iteration, idempotencySequence.Add(1))
	placedBody, err := g.doExpectStatus(ctx, http.MethodPost, "/v1/bets", betBody, token, map[string]string{
		"Idempotency-Key": idempotencyKey,
	}, http.StatusCreated)
	if err != nil {
		return err
	}
	var placedResponse struct {
		Data struct {
			BetID string `json:"bet_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(placedBody, &placedResponse); err != nil {
		return fmt.Errorf("decode place bet response: %w", err)
	}
	if placedResponse.Data.BetID == "" {
		return errors.New("place bet response missing bet_id")
	}
	if g.cfg.PollMax == 0 {
		return nil
	}

	betPath := "/v1/bets/" + url.PathEscape(placedResponse.Data.BetID)
	for poll := 0; poll < g.cfg.PollMax; poll++ {
		if poll > 0 {
			timer := time.NewTimer(g.cfg.PollInterval)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return ctx.Err()
			case <-timer.C:
			}
		}
		pollBody, err := g.doExpectStatus(ctx, http.MethodGet, betPath, nil, token, nil, http.StatusOK)
		if err != nil {
			return err
		}
		var pollResponse struct {
			Data struct {
				StatusText string `json:"status_text"`
			} `json:"data"`
		}
		if err := json.Unmarshal(pollBody, &pollResponse); err != nil {
			return fmt.Errorf("decode bet response: %w", err)
		}
		if terminalBetStatus(pollResponse.Data.StatusText) {
			return nil
		}
	}
	return fmt.Errorf("bet %s did not reach a terminal status after %d polls", placedResponse.Data.BetID, g.cfg.PollMax)
}

func terminalBetStatus(status string) bool {
	switch status {
	case "SETTLED", "REJECTED", "CANCELLED", "REVERSED":
		return true
	default:
		return false
	}
}

func (g *loadGenerator) doExpectStatus(ctx context.Context, method, path string, body any, token string, headers map[string]string, want int) ([]byte, error) {
	status, responseBody, err := g.do(ctx, method, path, body, token, headers)
	if err != nil {
		return nil, err
	}
	if status != want {
		return nil, fmt.Errorf("%s %s returned status %d, want %d", method, path, status, want)
	}
	return responseBody, nil
}
