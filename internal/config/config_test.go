package config

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	cases := []struct {
		name, input, field string
		valid              bool
	}{
		{"valid", `{"version":1,"listenAddress":"127.0.0.1:8080"}`, "", true},
		{"missing version", `{"listenAddress":"127.0.0.1:8080"}`, "version", false},
		{"invalid version", `{"version":0,"listenAddress":"127.0.0.1:8080"}`, "version", false},
		{"missing address", `{"version":1}`, "listenAddress", false},
		{"unknown field", `{"version":1,"listenAddress":"127.0.0.1:8080","secret":"value"}`, "secret", false},
		{"invalid address", `{"version":1,"listenAddress":"0.0.0.0:8080"}`, "listenAddress", false},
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
