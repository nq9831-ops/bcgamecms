package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRefreshReuseReturnsDedicatedError(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh); err == nil || err.Error() != "auth: refresh token reused" {
		t.Fatalf("reuse error = %v, want dedicated refresh reuse error", err)
	}
}

func TestRefreshReuseSurfacesFamilyRevokeFailure(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh1, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	access2, _, err := s.RefreshSession(ctx, refresh1)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if _, err := s.store.pool.Exec(ctx, `
		CREATE FUNCTION w27_fail_reuse_revoke() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.revoke_reason = 'REUSE_DETECTED' THEN
				RAISE EXCEPTION 'forced reuse revoke failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER w27_fail_reuse_revoke
		BEFORE UPDATE ON session_tokens
		FOR EACH ROW EXECUTE FUNCTION w27_fail_reuse_revoke()`); err != nil {
		t.Fatalf("install revoke failure trigger: %v", err)
	}

	_, _, err = s.RefreshSession(ctx, refresh1)
	if err == nil || errors.Is(err, ErrSessionReuse) {
		t.Fatalf("reuse with failed family revoke = %v, want revocation error", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access2); err != nil {
		t.Fatalf("failure trigger unexpectedly revoked access: %v", err)
	}
}

func TestRevokeSessionSupportsLegacySession(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")

	_, refresh, err := s.Login(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("legacy login: %v", err)
	}
	if err := s.RevokeSession(ctx, refresh); err != nil {
		t.Fatalf("revoke legacy refresh: %v", err)
	}
	var revokedAt *time.Time
	if err := s.store.pool.QueryRow(ctx,
		`SELECT revoked_at FROM sessions WHERE refresh_hash = $1`, sha256Hex(refresh)).
		Scan(&revokedAt); err != nil {
		t.Fatalf("query legacy session: %v", err)
	}
	if revokedAt == nil {
		t.Fatal("legacy session was not revoked")
	}
}

func TestLogoutRevokesFamilyAndIsIdempotent(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	access, refresh, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	gotUser, err := s.Logout(ctx, refresh, access)
	if err != nil || gotUser != userID {
		t.Fatalf("logout = %q, %v; want %q", gotUser, err, userID)
	}
	if _, err := s.ValidateAccessToken(ctx, access); err == nil {
		t.Fatal("access remained valid after logout")
	}
	if _, _, err := s.RefreshSession(ctx, refresh); err == nil {
		t.Fatal("refresh remained valid after logout")
	}
	if gotUser, err := s.Logout(ctx, refresh, ""); err != nil || gotUser != userID {
		t.Fatalf("repeated logout = %q, %v; want idempotent success", gotUser, err)
	}
	if gotUser, err := s.Logout(ctx, "unknown", ""); err != nil || gotUser != "" {
		t.Fatalf("unknown logout = %q, %v; want empty user and nil", gotUser, err)
	}
}

func TestLogoutRejectsCrossUserTokens(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")
	registerUser(t, s, "t1", "bobby")
	accessA, _, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login alice: %v", err)
	}
	accessB, refreshB, err := s.LoginWithSession(ctx, "t1", "bobby", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login bob: %v", err)
	}

	if _, err := s.Logout(ctx, refreshB, accessA); err == nil {
		t.Fatal("cross-user logout was accepted")
	}
	if got, err := s.ValidateAccessToken(ctx, accessA); err != nil || got == "" {
		t.Fatalf("alice access was revoked: %q, %v", got, err)
	}
	if got, err := s.ValidateAccessToken(ctx, accessB); err != nil || got == "" {
		t.Fatalf("bob access was revoked: %q, %v", got, err)
	}
	if _, _, err := s.RefreshSession(ctx, refreshB); err != nil {
		t.Fatalf("bob refresh was revoked: %v", err)
	}
}

func TestRevokeUserSessionsRevokesAllFamilies(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	registerUser(t, s, "t1", "bobby")
	access1, refresh1, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login 1: %v", err)
	}
	access2, refresh2, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login 2: %v", err)
	}
	_, legacyRefresh, err := s.Login(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("legacy login: %v", err)
	}
	otherAccess, _, err := s.LoginWithSession(ctx, "t1", "bobby", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login bob: %v", err)
	}

	if err := s.RevokeUserSessions(ctx, userID); err != nil {
		t.Fatalf("revoke user sessions: %v", err)
	}
	for _, access := range []string{access1, access2} {
		if _, err := s.ValidateAccessToken(ctx, access); err == nil {
			t.Fatal("user access remained valid after admin revoke")
		}
	}
	for _, refresh := range []string{refresh1, refresh2, legacyRefresh} {
		if _, _, err := s.RefreshSession(ctx, refresh); err == nil {
			t.Fatal("user refresh remained valid after admin revoke")
		}
	}
	if got, err := s.ValidateAccessToken(ctx, otherAccess); err != nil || got == "" {
		t.Fatalf("other user access was revoked: %q, %v", got, err)
	}
}

func TestRevokeSessionByIDRevokesOnlyFamily(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")
	access1, refresh1, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login 1: %v", err)
	}
	access2, refresh2, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login 2: %v", err)
	}
	var family1 string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT family_id FROM session_tokens WHERE token_hash = $1`, sha256Hex(refresh1)).Scan(&family1); err != nil {
		t.Fatalf("query family: %v", err)
	}

	if err := s.RevokeSessionByID(ctx, family1); err != nil {
		t.Fatalf("revoke family: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access1); err == nil {
		t.Fatal("access in revoked family remained valid")
	}
	if _, _, err := s.RefreshSession(ctx, refresh1); err == nil {
		t.Fatal("refresh in revoked family remained valid")
	}
	if got, err := s.ValidateAccessToken(ctx, access2); err != nil || got == "" {
		t.Fatalf("other family access was revoked: %q, %v", got, err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh2); err != nil {
		t.Fatalf("other family refresh was revoked: %v", err)
	}
}
