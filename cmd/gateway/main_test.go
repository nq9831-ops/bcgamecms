package main

import (
	"bcgame/internal/config"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthyConfigurationServesHealth(t *testing.T) {
	cfg, err := config.LoadString(`{"version":1,"listenAddress":"127.0.0.1:8080"}`)
	if err != nil {
		t.Fatal(err)
	}
	server := newServer(cfg)
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d", response.Code)
	}
}

func TestHealthDoesNotExposeTransactions(t *testing.T) {
	cfg, err := config.LoadString(`{"version":1,"listenAddress":"127.0.0.1:8080"}`)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	newServer(cfg).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/journal", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unexpected status = %d", response.Code)
	}
}
