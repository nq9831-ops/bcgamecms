package deposit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const ChainConfigEnv = "DEPOSIT_CHAIN_CONFIG"

// ChainRegistration identifies a USDT collection channel, not its readiness.
// A deployment uses one TRON network and USDT contract; the node endpoint is
// configured separately on the scheduler. Channel IDs are globally unique.
type ChainRegistration struct {
	TenantID string `json:"tenant_id"`
	Chain    string `json:"chain"`
	Contract string `json:"contract"`
}

// ParseChainRegistrations is shared by gateway, deposit and scheduler. No
// tenant, chain or asset contract is inferred from a channel's type or name.
func ParseChainRegistrations(raw string) (map[string]ChainRegistration, error) {
	registrations := make(map[string]ChainRegistration)
	if strings.TrimSpace(raw) == "" {
		return registrations, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	if token, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("%s JSON: %w", ChainConfigEnv, err)
	} else if token != json.Delim('{') {
		return nil, fmt.Errorf("%s must be an object", ChainConfigEnv)
	}
	var contract string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("%s JSON: %w", ChainConfigEnv, err)
		}
		channelID, ok := token.(string)
		if !ok || !validRegistrationID(channelID) || channelID == "sandbox" {
			return nil, fmt.Errorf("invalid or reserved channel id %q in %s", token, ChainConfigEnv)
		}
		if _, duplicate := registrations[channelID]; duplicate {
			return nil, fmt.Errorf("duplicate channel id %q in %s", channelID, ChainConfigEnv)
		}
		entry, err := readChainRegistration(decoder)
		if err != nil {
			return nil, fmt.Errorf("%s channel %q: %w", ChainConfigEnv, channelID, err)
		}
		if _, err := TronHexToBase58(entry.Contract); err != nil {
			return nil, fmt.Errorf("%s channel %q: invalid USDT contract: %w", ChainConfigEnv, channelID, err)
		}
		if !validRegistrationID(entry.TenantID) {
			return nil, fmt.Errorf("%s channel %q: explicit tenant_id is required", ChainConfigEnv, channelID)
		}
		if entry.Chain != ChainTRC20 {
			return nil, fmt.Errorf("%s channel %q: explicit %s chain is required", ChainConfigEnv, channelID, ChainTRC20)
		}
		entry.Contract = strings.ToLower(entry.Contract)
		if contract != "" && entry.Contract != contract {
			return nil, fmt.Errorf("%s channels must share one USDT contract", ChainConfigEnv)
		}
		contract = entry.Contract
		registrations[channelID] = entry
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("%s JSON: %w", ChainConfigEnv, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s JSON: unexpected trailing content", ChainConfigEnv)
	}
	return registrations, nil
}

func readChainRegistration(decoder *json.Decoder) (ChainRegistration, error) {
	var entry ChainRegistration
	token, err := decoder.Token()
	if err != nil {
		return entry, err
	}
	if token != json.Delim('{') {
		return entry, errors.New("registration must be an object")
	}
	fields := map[string]*string{"tenant_id": &entry.TenantID, "chain": &entry.Chain, "contract": &entry.Contract}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return entry, err
		}
		key, _ := token.(string)
		if dst, ok := fields[key]; !ok {
			return entry, fmt.Errorf("unknown field %q", key)
		} else if dst == nil {
			return entry, fmt.Errorf("duplicate field %q", key)
		} else if err := decoder.Decode(dst); err != nil {
			return entry, err
		}
		fields[key] = nil
	}
	_, err = decoder.Token()
	return entry, err
}

func validRegistrationID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id
}
