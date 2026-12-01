package main

import (
	"strings"
	"testing"
	"time"
)

func chainConfigJSON(chain string) string {
	return strings.Replace(validConfigJSON, `"tenants":["t1"]`, chain+`,"tenants":["t1"]`, 1)
}

func TestLoadConfigChainDefaultsForExistingConfig(t *testing.T) {
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), nil)
	if err != nil {
		t.Fatalf("existing config without a chain section must remain valid: %v", err)
	}
	if cfg.Chain.NodeURL != "" {
		t.Fatalf("chain node URL = %q, want empty (job disabled)", cfg.Chain.NodeURL)
	}
	if cfg.Chain.MaxBlocks != 50 {
		t.Fatalf("default chain maxBlocks = %d, want 50", cfg.Chain.MaxBlocks)
	}
	if cfg.Chain.Timeout != 10*time.Second {
		t.Fatalf("default chain timeout = %v, want 10s", cfg.Chain.Timeout)
	}
	if cfg.Intervals.ChainScan != 10*time.Second {
		t.Fatalf("default chainScan interval = %v, want 10s", cfg.Intervals.ChainScan)
	}
}

const testSharedChainConfig = `{"usdt_trc20":{"tenant_id":"t1","chain":"trc20","contract":"` + chainTestContractHex + `"}}`

func TestLoadConfigChainFromJSON(t *testing.T) {
	raw := chainConfigJSON(`"chain":{"nodeUrl":"https://node.example/","apiKey":"secret","contract":"` + chainTestContractHex + `","maxBlocks":25,"timeout":"5s"}`)
	raw = strings.Replace(raw, `"betRecovery":"5s",`, `"betRecovery":"5s","chainScan":"20s",`, 1)
	cfg, err := loadConfigFromJSON([]byte(raw), map[string]string{"DEPOSIT_CHAIN_CONFIG": testSharedChainConfig})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Chain.NodeURL != "https://node.example" {
		t.Fatalf("node URL = %q, want the trailing slash trimmed", cfg.Chain.NodeURL)
	}
	if cfg.Chain.APIKey != "secret" || cfg.Chain.Contract != chainTestContractHex {
		t.Fatalf("chain config = %+v", cfg.Chain)
	}
	if cfg.Chain.MaxBlocks != 25 || cfg.Chain.Timeout != 5*time.Second {
		t.Fatalf("maxBlocks/timeout = %d/%v, want 25/5s", cfg.Chain.MaxBlocks, cfg.Chain.Timeout)
	}
	if cfg.Intervals.ChainScan != 20*time.Second {
		t.Fatalf("chainScan interval = %v, want 20s", cfg.Intervals.ChainScan)
	}
}

func TestLoadConfigChainEnvironmentOverride(t *testing.T) {
	values := map[string]string{
		"SERVICE_CONFIG":                validConfigJSON,
		"SCHEDULER_CHAIN_NODE_URL":      "https://tron.example",
		"SCHEDULER_CHAIN_API_KEY":       "env-key",
		"SCHEDULER_CHAIN_CONTRACT":      chainTestContractHex,
		"DEPOSIT_CHAIN_CONFIG":          testSharedChainConfig,
		"SCHEDULER_CHAIN_MAX_BLOCKS":    "30",
		"SCHEDULER_CHAIN_TIMEOUT":       "7s",
		"SCHEDULER_INTERVAL_CHAIN_SCAN": "12s",
	}
	cfg, err := LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Chain.NodeURL != "https://tron.example" || cfg.Chain.APIKey != "env-key" || cfg.Chain.Contract != chainTestContractHex {
		t.Fatalf("chain config = %+v", cfg.Chain)
	}
	if cfg.Chain.MaxBlocks != 30 || cfg.Chain.Timeout != 7*time.Second || cfg.Intervals.ChainScan != 12*time.Second {
		t.Fatalf("maxBlocks/timeout/interval = %d/%v/%v, want 30/7s/12s",
			cfg.Chain.MaxBlocks, cfg.Chain.Timeout, cfg.Intervals.ChainScan)
	}
}

func TestLoadConfigChainUsesSharedContractAndTenantScope(t *testing.T) {
	raw := strings.Replace(validConfigJSON, `"tenants":["t1"]`, `"tenants":["t1","t2"]`, 1)
	values := map[string]string{
		"SERVICE_CONFIG":           raw,
		"SCHEDULER_CHAIN_NODE_URL": "http://127.0.0.1:9",
		"DEPOSIT_CHAIN_CONFIG":     `{"self_collection":{"tenant_id":"t2","chain":"trc20","contract":"` + strings.ToUpper(chainTestContractHex) + `"}}`,
	}
	cfg, err := LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := newChainScanJob(cfg, nil, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	scanner, ok := job.(chainScanJob)
	if !ok || scanner.contract != chainTestContractHex || scanner.chain != "trc20" || strings.Join(scanner.tenants, ",") != "t2" {
		t.Fatalf("unexpected scan target: %#v", job)
	}
	values["SCHEDULER_CHAIN_CONTRACT"] = "41" + strings.Repeat("1", 40)
	if _, err := LoadConfig(func(key string) string { return values[key] }, nil); err == nil || !strings.Contains(err.Error(), "contract") {
		t.Fatalf("conflicting legacy contract error = %v", err)
	}
}

func TestLoadConfigChainRejectsIndependentLegacyContract(t *testing.T) {
	values := map[string]string{
		"SERVICE_CONFIG":           validConfigJSON,
		"SCHEDULER_CHAIN_NODE_URL": "http://127.0.0.1:9",
		"SCHEDULER_CHAIN_CONTRACT": chainTestContractHex,
	}
	if _, err := LoadConfig(func(key string) string { return values[key] }, nil); err == nil || !strings.Contains(err.Error(), "DEPOSIT_CHAIN_CONFIG") {
		t.Fatalf("standalone scanner configuration error = %v", err)
	}
}

func TestLoadConfigChainRejectsUnscannableRegistration(t *testing.T) {
	for _, tc := range []struct{ name, node, tenant, want string }{
		{"no node", "", "t1", "node"},
		{"tenant not scheduled", "http://127.0.0.1:9", "other", "tenant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				"SERVICE_CONFIG":           validConfigJSON,
				"SCHEDULER_CHAIN_NODE_URL": tc.node,
				"DEPOSIT_CHAIN_CONFIG":     `{"self_collection":{"tenant_id":"` + tc.tenant + `","chain":"trc20","contract":"` + chainTestContractHex + `"}}`,
			}
			if _, err := LoadConfig(func(key string) string { return values[key] }, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("registration error = %v; want %s", err, tc.want)
			}
		})
	}
}

func TestLoadConfigChainValidation(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "node URL without contract",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example"}`),
			wantErr: "contract",
		},
		{
			name:    "invalid node URL scheme",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"ftp://node.example","contract":"` + chainTestContractHex + `"}`),
			wantErr: "nodeUrl",
		},
		{
			name:    "node URL with query",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example?token=secret","contract":"` + chainTestContractHex + `"}`),
			wantErr: "nodeUrl",
		},
		{
			name:    "negative maxBlocks",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example","contract":"` + chainTestContractHex + `","maxBlocks":-1}`),
			wantErr: "maxBlocks",
		},
		{
			name:    "unbounded maxBlocks",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example","contract":"` + chainTestContractHex + `","maxBlocks":5000}`),
			wantErr: "maxBlocks",
		},
		{
			name:    "invalid timeout",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example","contract":"` + chainTestContractHex + `","timeout":"later"}`),
			wantErr: "timeout",
		},
		{
			name:    "zero timeout",
			raw:     chainConfigJSON(`"chain":{"nodeUrl":"https://node.example","contract":"` + chainTestContractHex + `","timeout":"0s"}`),
			wantErr: "timeout",
		},
		{
			name:    "non integer maxBlocks env",
			raw:     validConfigJSON,
			env:     map[string]string{"SCHEDULER_CHAIN_MAX_BLOCKS": "many"},
			wantErr: "SCHEDULER_CHAIN_MAX_BLOCKS",
		},
		{
			name:    "invalid chainScan interval env",
			raw:     validConfigJSON,
			env:     map[string]string{"SCHEDULER_INTERVAL_CHAIN_SCAN": "soon"},
			wantErr: "chainScan",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"SERVICE_CONFIG": tt.raw}
			if strings.Contains(tt.raw, `"contract":`) {
				env["DEPOSIT_CHAIN_CONFIG"] = testSharedChainConfig
			}
			for key, value := range tt.env {
				env[key] = value
			}
			_, err := LoadConfig(func(key string) string { return env[key] }, nil)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
