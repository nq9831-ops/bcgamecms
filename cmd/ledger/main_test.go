package main

import (
	"bcgame/internal/config"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthyConfigurationServesHealth(t *testing.T) {
	cfg, err := config.LoadString(`{"version":1,"listenAddress":"127.0.0.1:8081"}`)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	newServer(cfg).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d", response.Code)
	}
}
