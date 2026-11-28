package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestLoginWithSessionIssuesRotatableTokens(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	access, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	gotUser, err := s.ValidateAccessToken(ctx, access)
	if err != nil || gotUser != userID {
		t.Fatalf("validate access = %q, %v; want %q", gotUser, err, userID)
	}

	// Two token rows: one access, one refresh, raw tokens never stored.
	var accessHashRows, refreshHashRows int
	if err := s.store.pool.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE kind = 1), count(*) FILTER (WHERE kind = 2) FROM session_tokens WHERE user_id = $1`,
		userID).Scan(&accessHashRows, &refreshHashRows); err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if accessHashRows != 1 || refreshHashRows != 1 {
		t.Fatalf("token rows access/refresh = %d/%d, want 1/1", accessHashRows, refreshHashRows)
	}
	var stored string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT encode(token_hash, 'hex') FROM session_tokens WHERE kind = 2 AND user_id = $1`,
		userID).Scan(&stored); err != nil {
		t.Fatalf("query token hash: %v", err)
	}
	if stored == refresh {
		t.Fatal("session_tokens must store hashes, never raw tokens")
	}
}

func TestRefreshSessionRotatesAndRevokesOld(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	access, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	newAccess, newRefresh, err := s.RefreshSession(ctx, refresh)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if newAccess == access || newRefresh == refresh {
		t.Fatal("rotation must issue fresh tokens")
	}
	gotUser, err := s.ValidateAccessToken(ctx, newAccess)
	if err != nil || gotUser != userID {
		t.Fatalf("validate rotated access = %q, %v", gotUser, err)
	}

	var oldID, oldReason string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT id, COALESCE(revoke_reason, '') FROM session_tokens WHERE token_hash = $1`,
		sha256Hex(refresh)).Scan(&oldID, &oldReason); err != nil {
		t.Fatalf("query old refresh: %v", err)
	}
	if oldReason != reasonRotated {
		t.Fatalf("old refresh revoke_reason = %q, want %q", oldReason, reasonRotated)
	}
	var newID string
	var rotatedFrom *string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT id, rotated_from FROM session_tokens WHERE token_hash = $1`,
		sha256Hex(newRefresh)).Scan(&newID, &rotatedFrom); err != nil {
		t.Fatalf("query new refresh: %v", err)
	}
	if rotatedFrom == nil || *rotatedFrom != oldID {
		t.Fatalf("new refresh rotated_from = %v, want %q", rotatedFrom, oldID)
	}

	// The rotated chain keeps working.
	if _, _, err := s.RefreshSession(ctx, newRefresh); err != nil {
		t.Fatalf("refresh rotated chain: %v", err)
	}
}

func TestRefreshReuseRevokesFamily(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh1, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	access2, refresh2, err := s.RefreshSession(ctx, refresh1)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}

	// Replaying the rotated-out refresh is treated as theft: whole family dies.
	if _, _, err := s.RefreshSession(ctx, refresh1); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("reuse error = %v, want ErrSessionRevoked", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access2); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("family access after reuse = %v, want ErrSessionRevoked", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh2); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("family refresh after reuse = %v, want ErrSessionRevoked", err)
	}

	var reason string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT revoke_reason FROM session_tokens WHERE token_hash = $1`,
		sha256Hex(refresh2)).Scan(&reason); err != nil {
		t.Fatalf("query family reason: %v", err)
	}
	if reason != reasonReuseDetected {
		t.Fatalf("family revoke reason = %q, want %q", reason, reasonReuseDetected)
	}
}

func TestRefreshRejectsAccessToken(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	access, _, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, _, err := s.RefreshSession(ctx, access); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("refresh with access token error = %v, want ErrSessionInvalid", err)
	}
}

func TestRefreshExpired(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	s.now = func() time.Time { return time.Now().Add(refreshTTL + time.Hour) }
	if _, _, err := s.RefreshSession(ctx, refresh); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expired refresh error = %v, want ErrSessionExpired", err)
	}
}

func TestValidateAccessTokenExpired(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	access, _, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access); err != nil {
		t.Fatalf("fresh access token: %v", err)
	}
	s.now = func() time.Time { return time.Now().Add(accessTTL + time.Minute) }
	if _, err := s.ValidateAccessToken(ctx, access); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expired access error = %v, want ErrSessionExpired", err)
	}
}

func TestValidateAccessTokenUnknown(t *testing.T) {
	s := setupAuth(t)
	if _, err := s.ValidateAccessToken(context.Background(), "not-a-token"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("unknown access error = %v, want ErrSessionInvalid", err)
	}
}

func TestRevokeSession(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	access, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if err := s.RevokeSession(ctx, refresh); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("access after revoke = %v, want ErrSessionRevoked", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("refresh after revoke = %v, want ErrSessionRevoked", err)
	}

	// Revoking a single access token kills only that token.
	access2, refresh2, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login 2: %v", err)
	}
	if err := s.RevokeSession(ctx, access2); err != nil {
		t.Fatalf("revoke access: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access2); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("revoked access error = %v, want ErrSessionRevoked", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh2); err != nil {
		t.Fatalf("refresh after access revoke must still work: %v", err)
	}
}

func TestRevokeUnknownSession(t *testing.T) {
	s := setupAuth(t)
	if err := s.RevokeSession(context.Background(), "not-a-token"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("revoke unknown error = %v, want ErrSessionInvalid", err)
	}
}

// TestConcurrentRefreshSingleWinner proves the rotation revoke is atomic:
// exactly one of two simultaneous refreshes may win, and the loser's reuse
// signal kills the family.
func TestConcurrentRefreshSingleWinner(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	start := make(chan struct{})
	results := make([]error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, results[i] = s.RefreshSession(ctx, refresh)
		}(i)
	}
	close(start)
	wg.Wait()

	wins := 0
	for i, err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrSessionRevoked):
			// reuse detection: acceptable outcome for the loser
		default:
			t.Fatalf("refresh %d unexpected error: %v", i, err)
		}
	}
	if wins != 1 {
		t.Fatalf("successful refreshes = %d, want exactly 1", wins)
	}
}
