// Package config parses the versioned service configuration contract.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// Config mirrors contracts/schemas/config/service/v1.json.
type Config struct {
	Version       int    `json:"version"`
	ListenAddress string `json:"listenAddress"`
}

// Load rejects unknown fields, invalid values and trailing documents before binding a listener.
func Load(input io.Reader) (Config, error) {
	var cfg Config
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, errors.New("config: trailing JSON value")
		}
		return Config{}, fmt.Errorf("config: trailing JSON: %w", err)
	}
	if cfg.Version != 1 {
		return Config{}, errors.New("config: version must equal 1")
	}
	host, port, err := net.SplitHostPort(cfg.ListenAddress)
	if err != nil || (host != "127.0.0.1" && host != "0.0.0.0") {
		return Config{}, errors.New("config: listenAddress must be a loopback or wildcard TCP address")
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 || strings.HasPrefix(port, "0") {
		return Config{}, errors.New("config: listenAddress port must be 1..65535")
	}
	return cfg, nil
}

func LoadString(s string) (Config, error) { return Load(strings.NewReader(s)) }
