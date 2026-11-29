package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestKubernetesLedgerConfigIsValid(t *testing.T) {
	data, err := os.ReadFile("../../deploy/k8s/ledger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^\s+config\.json: \|\n\s+(\{[^\n]+\})`).FindSubmatch(data)
	if len(match) != 2 {
		t.Fatal("ledger ConfigMap config.json not found")
	}
	cfg, err := Load(strings.NewReader(string(match[1])))
	if err != nil {
		t.Fatalf("ledger deployment config: %v", err)
	}
	if cfg.ListenAddress != "0.0.0.0:8080" {
		t.Fatalf("ledger listenAddress = %q", cfg.ListenAddress)
	}
}

func TestLoad(t *testing.T) {
	cases := []struct {
		name, input, field string
		valid              bool
	}{
		{"valid", `{"version":1,"listenAddress":"127.0.0.1:8080"}`, "", true},
		{"valid container bind", `{"version":1,"listenAddress":"0.0.0.0:8080"}`, "", true},
		{"missing version", `{"listenAddress":"127.0.0.1:8080"}`, "version", false},
		{"invalid version", `{"version":0,"listenAddress":"127.0.0.1:8080"}`, "version", false},
		{"missing address", `{"version":1}`, "listenAddress", false},
		{"unknown field", `{"version":1,"listenAddress":"127.0.0.1:8080","secret":"value"}`, "secret", false},
		{"invalid address", `{"version":1,"listenAddress":"192.0.2.1:8080"}`, "listenAddress", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(strings.NewReader(tc.input))
			if tc.valid && (err != nil || cfg.Version != 1) {
				t.Fatalf("Load: %#v, %v", cfg, err)
			}
			if !tc.valid && (err == nil || !strings.Contains(err.Error(), tc.field)) {
				t.Fatalf("expected %s error, got %v", tc.field, err)
			}
		})
	}
}
