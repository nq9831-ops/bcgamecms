package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	payoutStatusPending    = 1
	payoutStatusSucceeded  = 2
	payoutStatusFailed     = 3
	payoutStatusUnknown    = 4
	payoutPollDefaultLimit = 100
	payoutPollMaxLimit     = 500
)

type depositSweepJob struct {
	client   *schedulerHTTPClient
	endpoint string
	interval time.Duration
	logger   *slog.Logger
}

func (j depositSweepJob) Name() string            { return "depositSweep" }
func (j depositSweepJob) Interval() time.Duration { return j.interval }
func (j depositSweepJob) Run(ctx context.Context) error {
	body, err := j.client.do(ctx, http.MethodPost, strings.TrimRight(j.endpoint, "/")+"/internal/sweep-deposits", []byte(`{"limit":100}`), "")
	if err != nil {
		return err
	}
	if j.logger != nil {
		j.logger.Info("deposit sweep completed", "response_bytes", len(body))
	}
	return nil
}

type kycHTTPJob struct {
	name     string
	client   *schedulerHTTPClient
	endpoint string
	interval time.Duration
	logger   *slog.Logger
}

func (j kycHTTPJob) Name() string            { return j.name }
func (j kycHTTPJob) Interval() time.Duration { return j.interval }
func (j kycHTTPJob) Run(ctx context.Context) error {
	body, err := j.client.do(ctx, http.MethodPost, j.endpoint, []byte(`{"limit":100}`), "")
	if err != nil {
		return err
	}
	if j.logger != nil {
		j.logger.Info("KYC job completed", "job", j.name, "response_bytes", len(body))
	}
	return nil
}

type payoutPendingOrder struct {
	ID       string `json:"id"`
	TenantID string `json:"tenant_id"`
	Channel  string `json:"channel"`
}

type payoutPollJob struct {
	client   *schedulerHTTPClient
	endpoint string
	tenants  []string
	limit    int
	interval time.Duration
	logger   *slog.Logger
}

func (j payoutPollJob) Name() string            { return "payoutPoll" }
func (j payoutPollJob) Interval() time.Duration { return j.interval }
func (j payoutPollJob) Run(ctx context.Context) error {
	var errs []error
	for _, tenant := range j.tenants {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := j.pollTenant(ctx, tenant); err != nil {
			errs = append(errs, fmt.Errorf("payout tenant %s: %w", tenant, err))
			if ctx.Err() != nil {
				return errors.Join(errs...)
			}
		}
	}
	return errors.Join(errs...)
}

func (j payoutPollJob) pollTenant(ctx context.Context, tenant string) error {
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	limit := j.limit
	if limit <= 0 {
		limit = payoutPollDefaultLimit
	}
	seen := make(map[string]struct{})
	var errs []error
	limitReached := false
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		listURL := strings.TrimRight(j.endpoint, "/") + "/internal/payout-pending?tenant_id=" + url.QueryEscape(tenant) + "&limit=" + strconv.Itoa(limit)
		data, err := j.client.do(ctx, http.MethodGet, listURL, nil, "")
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("list pending: %w", err))...)
		}
		var response struct {
			Items []payoutPendingOrder `json:"items"`
		}
		if err := json.Unmarshal(data, &response); err != nil {
			return errors.Join(append(errs, fmt.Errorf("decode pending: %w", err))...)
		}

		newItems := 0
		for _, item := range response.Items {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(errs, err)...)
			}
			if item.ID == "" {
				errs = append(errs, errors.New("pending withdrawal has empty id"))
				continue
			}
			if _, exists := seen[item.ID]; exists {
				continue
			}
			seen[item.ID] = struct{}{}
			newItems++
			itemTenant := item.TenantID
			if itemTenant == "" {
				itemTenant = tenant
			}
			if itemTenant != tenant {
				err := fmt.Errorf("withdrawal %s tenant mismatch", item.ID)
				errs = append(errs, err)
				logger.Error("payout rejected", "withdrawal_id", item.ID, "class", "protocol", "error", err)
				continue
			}
			if strings.TrimSpace(item.Channel) == "" {
				err := fmt.Errorf("withdrawal %s has empty channel", item.ID)
				errs = append(errs, err)
				logger.Error("payout rejected", "withdrawal_id", item.ID, "class", "protocol", "error", err)
				continue
			}
			if err := j.startPayout(ctx, itemTenant, item, logger); err != nil {
				errs = append(errs, fmt.Errorf("withdrawal %s: %w", item.ID, err))
				logger.Error("payout failed", "withdrawal_id", item.ID, "class", classifyHTTPError(err), "error", err)
				if ctx.Err() != nil {
					return errors.Join(errs...)
				}
			}
		}
		if len(response.Items) < limit {
			break
		}
		if newItems == 0 {
			if limit >= payoutPollMaxLimit {
				limitReached = true
				break
			}
			limit *= 2
			if limit > payoutPollMaxLimit {
				limit = payoutPollMaxLimit
			}
		}
	}
	if limitReached {
		logger.Warn("payout pending scan limit reached; older unknown payouts may remain", "tenant_id", tenant, "limit", payoutPollMaxLimit)
	}
	return errors.Join(errs...)
}

func (j payoutPollJob) startPayout(ctx context.Context, tenant string, item payoutPendingOrder, logger *slog.Logger) error {
	body, err := json.Marshal(struct {
		TenantID string `json:"tenant_id"`
		Channel  string `json:"channel"`
	}{TenantID: tenant, Channel: item.Channel})
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(j.endpoint, "/") + "/v1/admin/withdrawals/" + url.PathEscape(item.ID) + "/payout"
	data, err := j.client.do(ctx, http.MethodPost, endpoint, body, "")
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("empty payout result")
	}
	var attempt struct {
		Status int16 `json:"status"`
	}
	if err := json.Unmarshal(data, &attempt); err != nil {
		return fmt.Errorf("decode payout result: %w", err)
	}
	if attempt.Status < payoutStatusPending || attempt.Status > payoutStatusUnknown {
		return fmt.Errorf("invalid payout result status %d", attempt.Status)
	}
	if attempt.Status == payoutStatusUnknown {
		logger.Warn("payout result unknown; withdrawal remains paying", "withdrawal_id", item.ID, "tenant_id", tenant)
	}
	return nil
}

type httpJobsJob struct {
	configs  []HTTPJobConfig
	client   *schedulerHTTPClient
	logger   *slog.Logger
	interval time.Duration
	now      func() time.Time
	next     map[string]time.Time
}

func newHTTPJobsJob(configs []HTTPJobConfig, client *schedulerHTTPClient, logger *slog.Logger) *httpJobsJob {
	interval := defaultJobInterval
	for index, config := range configs {
		if index == 0 || config.Interval < interval {
			interval = config.Interval
		}
	}
	return &httpJobsJob{configs: configs, client: client, logger: logger, interval: interval, now: time.Now}
}

func (j *httpJobsJob) Name() string            { return "httpJobs" }
func (j *httpJobsJob) Interval() time.Duration { return j.interval }
func (j *httpJobsJob) Run(ctx context.Context) error {
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	now := j.now()
	if j.next == nil {
		j.next = make(map[string]time.Time, len(j.configs))
	}
	var errs []error
	for _, config := range j.configs {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if due, ok := j.next[config.Name]; ok && now.Before(due) {
			continue
		}
		j.next[config.Name] = now.Add(config.Interval)
		_, err := j.client.do(ctx, config.Method, config.URL, config.Body, config.TenantID)
		if err != nil {
			wrapped := fmt.Errorf("http job %s: %w", config.Name, err)
			errs = append(errs, wrapped)
			logger.Error("http job failed", "job", config.Name, "class", classifyHTTPError(err), "error", err)
			continue
		}
		logger.Info("http job completed", "job", config.Name)
	}
	return errors.Join(errs...)
}
