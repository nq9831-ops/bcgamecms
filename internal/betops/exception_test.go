package betops

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

func TestRaiseAndMergeException(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	e1, err := s.RaiseException(ctx, "t1", Exception{
		ID: "e1", Type: ExceptionTimeout, Severity: 2,
		Payload: json.RawMessage(`{"src":"scan"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if e1.ID != "e1" || e1.Status != ExceptionOpen {
		t.Fatalf("unexpected exception: %+v", e1)
	}
	// duplicate: same type, no bet/round → merged into same id, severity bumped
	e2, err := s.RaiseException(ctx, "t1", Exception{
		ID: "e2", Type: ExceptionTimeout, Severity: 3,
		Payload: json.RawMessage(`{"src":"retry"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if e2.ID != "e1" {
		t.Fatalf("duplicate not merged: got id %s want e1", e2.ID)
	}
	if e2.Severity != 3 {
		t.Fatalf("merged severity=%d want 3", e2.Severity)
	}
}

func TestClaimConcurrencySingleWinner(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.RaiseException(ctx, "t1", Exception{ID: "ec", Type: ExceptionDuplicate, Severity: 1}); err != nil {
		t.Fatal(err)
	}
	const workers = 6
	var wg sync.WaitGroup
	ok := make(chan bool, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := s.ClaimException(ctx, "t1", "ec", "owner"+string(rune('a'+n)))
			ok <- err == nil
		}(i)
	}
	wg.Wait()
	close(ok)
	winners := 0
	for won := range ok {
		if won {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("claim winners=%d want 1", winners)
	}
	got, _ := s.GetException(ctx, "t1", "ec")
	if got.Status != ExceptionInProgress || got.OwnerID == nil {
		t.Fatalf("exception not in progress: %+v", got)
	}
}

func TestResolveRequiresConclusionAndBatchRollsBack(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	bet1, bet2 := "bet-er1", "bet-er2"
	for i, id := range []string{"er1", "er2"} {
		betID := bet1
		if i == 1 {
			betID = bet2
		}
		if _, err := s.RaiseException(ctx, "t1", Exception{ID: id, Type: ExceptionLimit, Severity: 1, BetID: &betID}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ResolveException(ctx, "t1", "er1", ""); err == nil {
		t.Fatal("empty conclusion must be rejected")
	} else if v, ok := err.(*Violation); !ok || v.Code != "BOB_EXCEPTION_CONCLUSION_REQUIRED" {
		t.Fatalf("want conclusion required, got %v", err)
	}
	// batch with one already-resolved id must roll back the whole batch
	if _, err := s.ResolveException(ctx, "t1", "er1", "maintain"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BatchResolve(ctx, "t1", "cancel", []string{"er2", "er1"}); err == nil {
		t.Fatal("expected batch conflict rollback")
	}
	got, _ := s.GetException(ctx, "t1", "er2")
	if got.Status != ExceptionOpen {
		t.Fatalf("er2 should still be open after rollback, status=%d", got.Status)
	}
	// valid batch
	res, err := s.BatchResolve(ctx, "t1", "cancel", []string{"er2"})
	if err != nil || len(res) != 1 {
		t.Fatalf("valid batch failed: %v %+v", err, res)
	}
}

func TestReleaseExpired(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// claim an exception then backdate its creation past SLA
	if _, err := s.RaiseException(ctx, "t1", Exception{ID: "ex", Type: ExceptionSettleFailed, Severity: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimException(ctx, "t1", "ex", "owner1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE bet_exceptions SET created_at = now() - interval '48 hours' WHERE id='ex'`); err != nil {
		t.Fatal(err)
	}
	cands, err := s.EscalationCandidates(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 {
		t.Fatalf("escalation candidates=%d want 1", len(cands))
	}
	n, err := s.ReleaseExpired(ctx, "t1")
	if err != nil || n != 1 {
		t.Fatalf("release expired n=%d err=%v", n, err)
	}
	got, _ := s.GetException(ctx, "t1", "ex")
	if got.Status != ExceptionOpen || got.OwnerID != nil {
		t.Fatalf("not released: %+v", got)
	}
}
