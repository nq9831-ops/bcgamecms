package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5/pgxpool"
)

type depositHTTPChannelConfig struct {
	BaseURL string `json:"base_url"`
	Token   string `json:"token"`
	Timeout string `json:"timeout"`
}

// depositChainChannelConfig configures an on-chain collection channel. The
// TRC20 adapter answers queries from locally recorded chain facts; the contract
// is validated at startup so a misconfigured collection asset fails fast instead
// of silently collecting nothing. The TRON node endpoint belongs to the
// scheduler, the only component that reads blocks.
type depositChainChannelConfig struct {
	// Chain defaults to trc20, the only chain this phase collects on.
	Chain string `json:"chain"`
	// Contract is the USDT contract in TRON hex form (41-prefixed, 21 bytes).
	Contract string `json:"contract"`
}

// loadDepositAdapters validates all channel settings before the service starts.
// DEPOSIT_CHANNELS is a comma-separated channel-id allowlist; its default is the
// local sandbox only. Every selected HTTP channel needs a matching entry in
// DEPOSIT_CHANNEL_CONFIG and every selected on-chain channel a matching entry in
// DEPOSIT_CHAIN_CONFIG; unselected configuration is rejected as unknown.
func loadDepositAdapters(pool *pgxpool.Pool) (map[string]deposit.Adapter, error) {
	configs, err := parseDepositHTTPChannelConfigs(os.Getenv("DEPOSIT_CHANNEL_CONFIG"))
	if err != nil {
		return nil, err
	}
	chainConfigs, err := parseDepositChainChannelConfigs(os.Getenv("DEPOSIT_CHAIN_CONFIG"))
	if err != nil {
		return nil, err
	}

	rawChannels := strings.TrimSpace(os.Getenv("DEPOSIT_CHANNELS"))
	if rawChannels == "" {
		rawChannels = "sandbox"
	}
	selected := make(map[string]bool)
	var channelIDs []string
	for _, rawID := range strings.Split(rawChannels, ",") {
		channelID := strings.TrimSpace(rawID)
		if channelID == "" {
			return nil, errors.New("deposit: DEPOSIT_CHANNELS contains an empty channel id")
		}
		if !selected[channelID] {
			selected[channelID] = true
			channelIDs = append(channelIDs, channelID)
		}
	}
	for channelID := range configs {
		if !selected[channelID] {
			return nil, fmt.Errorf("deposit: channel %q has adapter configuration but is not selected in DEPOSIT_CHANNELS", channelID)
		}
	}
	for channelID := range chainConfigs {
		if !selected[channelID] {
			return nil, fmt.Errorf("deposit: channel %q has chain configuration but is not selected in DEPOSIT_CHANNELS", channelID)
		}
		if _, alsoHTTP := configs[channelID]; alsoHTTP {
			return nil, fmt.Errorf("deposit: channel %q is configured for both HTTP and chain collection", channelID)
		}
	}

	adapters := make(map[string]deposit.Adapter, len(channelIDs))
	for _, channelID := range channelIDs {
		if channelID == "sandbox" {
			if _, overridden := configs[channelID]; overridden {
				return nil, errors.New("deposit: sandbox is a reserved channel id and cannot have HTTP configuration")
			}
			if _, overridden := chainConfigs[channelID]; overridden {
				return nil, errors.New("deposit: sandbox is a reserved channel id and cannot have chain configuration")
			}
			adapters[channelID] = deposit.NewSandboxAdapter(channelID, func(ctx context.Context, orderID string) (int64, error) {
				var amount int64
				if err := pool.QueryRow(ctx, `SELECT amount_minor FROM deposit_orders WHERE id = $1`, orderID).Scan(&amount); err != nil {
					return 0, fmt.Errorf("load order amount: %w", err)
				}
				return amount, nil
			})
			continue
		}

		if chainCfg, onChain := chainConfigs[channelID]; onChain {
			chain := strings.TrimSpace(chainCfg.Chain)
			if chain == "" {
				chain = deposit.ChainTRC20
			}
			if chain != deposit.ChainTRC20 {
				return nil, fmt.Errorf("deposit: unsupported chain %q for channel %q", chain, channelID)
			}
			contract := strings.TrimSpace(chainCfg.Contract)
			if contract == "" {
				return nil, fmt.Errorf("deposit: USDT contract is required for channel %q", channelID)
			}
			// Validate the hex form now: a typo here would silently collect nothing.
			if _, err := deposit.TronHexToBase58(contract); err != nil {
				return nil, fmt.Errorf("deposit: invalid USDT contract for channel %q: %w", channelID, err)
			}
			adapters[channelID] = deposit.NewTRC20Adapter(pool, chain)
			continue
		}

		channelCfg, ok := configs[channelID]
		if !ok {
			return nil, fmt.Errorf("deposit: no adapter configuration for selected channel %q", channelID)
		}
		if strings.TrimSpace(channelCfg.Timeout) == "" {
			return nil, fmt.Errorf("deposit: timeout is required for channel %q", channelID)
		}
		timeout, err := time.ParseDuration(channelCfg.Timeout)
		if err != nil {
			return nil, fmt.Errorf("deposit: invalid timeout for channel %q: %w", channelID, err)
		}
		if timeout <= 0 {
			return nil, fmt.Errorf("deposit: timeout must be positive for channel %q", channelID)
		}
		adapter, err := deposit.NewHTTPAdapter(deposit.HTTPAdapterConfig{
			ChannelID: channelID, BaseURL: channelCfg.BaseURL, Token: channelCfg.Token, Timeout: timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("deposit: configure channel %q: %w", channelID, err)
		}
		adapters[channelID] = adapter
	}
	return adapters, nil
}

func parseDepositHTTPChannelConfigs(raw string) (map[string]depositHTTPChannelConfig, error) {
	return parseDepositChannelConfigs[depositHTTPChannelConfig](raw, "DEPOSIT_CHANNEL_CONFIG")
}

func parseDepositChainChannelConfigs(raw string) (map[string]depositChainChannelConfig, error) {
	return parseDepositChannelConfigs[depositChainChannelConfig](raw, "DEPOSIT_CHAIN_CONFIG")
}

// parseDepositChannelConfigs decodes a channel-id keyed adapter configuration
// map. Every adapter kind shares the same strictness: exactly one JSON object,
// no unknown fields, no trailing values and no padded channel ids.
func parseDepositChannelConfigs[T any](raw, envName string) (map[string]T, error) {
	configs := make(map[string]T)
	if strings.TrimSpace(raw) == "" {
		return configs, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var entries map[string]json.RawMessage
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("deposit: invalid %s JSON: %w", envName, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("deposit: invalid %s JSON: multiple values", envName)
	}
	if entries == nil {
		return nil, fmt.Errorf("deposit: %s must be an object", envName)
	}
	for channelID, entry := range entries {
		if channelID == "" || strings.TrimSpace(channelID) != channelID {
			return nil, fmt.Errorf("deposit: invalid channel id %q in %s", channelID, envName)
		}
		var cfg T
		entryDecoder := json.NewDecoder(bytes.NewReader(entry))
		entryDecoder.DisallowUnknownFields()
		if err := entryDecoder.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("deposit: invalid configuration for channel %q: %w", channelID, err)
		}
		configs[channelID] = cfg
	}
	return configs, nil
}
