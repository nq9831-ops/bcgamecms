package support

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type evidenceFake struct {
	bundle EvidenceBundle
	err    error
	calls  int
}

func (f *evidenceFake) Fetch(_ context.Context, _ string, _ EvidenceQuery) (EvidenceBundle, error) {
	f.calls++
	return f.bundle, f.err
}

func TestCollectEvidenceMarksMissingAndNeverFabricatesVideo(t *testing.T) {
	source := &evidenceFake{bundle: EvidenceBundle{
		Bet:    &BetEvidence{BetID: "bet-1", Snapshot: `{"odds":[2.1]}`},
		Odds:   &OddsEvidence{BetID: "bet-1", Snapshot: `[{"market":"win","odds":2.1}]`},
		Ledger: []LedgerEvidence{{EntryID: "le-1", AmountMinor: -1000}},
		Logins: []LoginEvidence{{IP: "203.0.113.1"}},
	}}
	store, _, _ := setupDisputeEnv(t, DisputeDeps{Evidence: source})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("bet", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	chain, err := store.CollectEvidence(ctx, "t1", dispute.ID)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if source.calls != 1 {
		t.Fatalf("evidence source calls = %d", source.calls)
	}
	if chain.Complete || len(chain.Missing) != 2 || chain.Completeness != 4.0/6.0 {
		t.Fatalf("wrong completeness: %+v", chain)
	}
	for _, kind := range chain.Missing {
		if kind != EvidenceDraw && kind != EvidenceVideo {
			t.Fatalf("unexpected missing kind %q", kind)
		}
	}
	for _, item := range chain.Items {
		if item.Kind == EvidenceVideo && (item.Status != EvidenceMissing || !strings.Contains(item.Note, "缺失")) {
			t.Fatalf("video must be explicitly missing: %+v", item)
		}
	}
	if !bytes.Contains([]byte(mustJSON(t, chain)), []byte("缺失")) {
		t.Fatalf("chain payload must expose missing note: %s", mustJSON(t, chain))
	}
}

func TestEvidenceHTTPEndpoint(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("fund", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	mux := http.NewServeMux()
	store.RegisterDisputeRoutes(mux)
	payload := `{"tenant_id":"t1"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/disputes/"+dispute.ID+"/evidence", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("evidence HTTP: %d %s", rec.Code, rec.Body.String())
	}
	var chain EvidenceChain
	if err := json.Unmarshal(rec.Body.Bytes(), &chain); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !chain.Complete && len(chain.Missing) == 0 {
		t.Fatalf("chain must report missing kinds: %+v", chain)
	}
	foundVideo := false
	for _, item := range chain.Items {
		if item.Kind == EvidenceVideo {
			foundVideo = true
			if item.Status != EvidenceMissing {
				t.Fatalf("video must never be fabricated: %+v", item)
			}
		}
	}
	if !foundVideo {
		t.Fatalf("video index item missing entirely: %+v", chain)
	}
}

func TestEvidenceSourceFailureIsMarkedButNotFatal(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{Evidence: &evidenceFake{err: errors.New("betops down")}})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("bet", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	chain, err := store.CollectEvidence(ctx, "t1", dispute.ID)
	if err != nil {
		t.Fatalf("source failure must degrade to missing evidence: %v", err)
	}
	if len(chain.Missing) != len(chain.Required) {
		t.Fatalf("all evidence must be marked missing: %+v", chain)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return body
}
