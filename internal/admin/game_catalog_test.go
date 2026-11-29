package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminGameCatalogSwitchesAndAudit(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/games?tenant_id=t1", nil)
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list games = %d body=%s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Items []struct {
			GameID         string `json:"game_id"`
			DisplayEnabled bool   `json:"display_enabled"`
			AcceptingBets  bool   `json:"accepting_bets"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 10 {
		t.Fatalf("admin games = %d, want 10", len(listed.Items))
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/v1/admin/games/speed-baccarat/display", bytes.NewBufferString(`{"tenant_id":"t1","enabled":false}`))
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide game = %d body=%s", rec.Code, rec.Body.String())
	}
	var item struct {
		DisplayEnabled bool `json:"display_enabled"`
		AcceptingBets  bool `json:"accepting_bets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	if item.DisplayEnabled || item.AcceptingBets {
		t.Fatalf("hide did not disable betting: %+v", item)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/v1/admin/games/speed-baccarat/accepting", bytes.NewBufferString(`{"tenant_id":"t1","accepting":true}`))
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("enable hidden betting = %d body=%s", rec.Code, rec.Body.String())
	}

	var actor, action string
	if err := env.pool.QueryRow(context.Background(), `SELECT actor, action FROM `+gameTestSchema+`.game_catalog_audit WHERE game_id='speed-baccarat' ORDER BY id DESC LIMIT 1`).Scan(&actor, &action); err != nil {
		t.Fatal(err)
	}
	if actor != adminTestActor || action != "display_disabled" {
		t.Fatalf("catalog audit = %q/%q", actor, action)
	}
}
