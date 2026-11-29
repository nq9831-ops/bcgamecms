package risk

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestConcurrentEvaluateForSameUserIsSafeAndPersistsEveryDecision(t *testing.T) {
	store, pool := setupRuleStore(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store = NewStore(pool, WithClock(newFakeClock(now)))
	req := validRequest()
	addRule(t, pool, ruleParams{
		TenantID: req.TenantID, Code: "velocity", RuleType: "velocity", Scene: req.Scene, SubjectType: "user",
		ThresholdCount: pointer(int64(1)), WindowSeconds: pointer(int64(60)), Action: Review, Score: 20, Enabled: true,
	})
	seedEvent(t, pool, req, now)

	const workers = 24
	start := make(chan struct{})
	errors := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			decision, err := store.Evaluate(context.Background(), req)
			if err != nil {
				errors <- err
				return
			}
			if decision.Action != Review || decision.Score != 20 || len(decision.RuleIDs) != 1 {
				errors <- fmt.Errorf("unexpected decision: %+v", decision)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}

	if count := countDecisions(t, pool); count != workers {
		t.Fatalf("decision count = %d, want %d", count, workers)
	}
	var eventCount int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM risk_events").Scan(&eventCount); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventCount != 1 {
		t.Fatalf("event count = %d, want 1", eventCount)
	}
}

func TestEvaluateReturnsErrorWhenDecisionCannotBePersisted(t *testing.T) {
	store, pool := setupRuleStore(t)
	_, err := pool.Exec(context.Background(), `
		CREATE FUNCTION risk_reject_decision() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'decision rejected by test';
		END;
		$$;
		CREATE TRIGGER risk_reject_decision_trigger
		BEFORE INSERT ON risk_decisions
		FOR EACH ROW EXECUTE FUNCTION risk_reject_decision();`)
	if err != nil {
		t.Fatalf("install decision failure trigger: %v", err)
	}

	if _, err := store.Evaluate(context.Background(), validRequest()); err == nil {
		t.Fatal("Evaluate succeeded, want persistence error")
	}
	if count := countDecisions(t, pool); count != 0 {
		t.Fatalf("decision count = %d, want 0", count)
	}
}
