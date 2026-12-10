package support

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMaskingHelpers(t *testing.T) {
	if got := MaskPhone("13812345678"); got != "138****5678" {
		t.Fatalf("MaskPhone = %q", got)
	}
	if got := MaskEmail("alice.example@example.com"); got != "ali***@example.com" {
		t.Fatalf("MaskEmail = %q", got)
	}
	if got := MaskPhone("123"); got != "***" {
		t.Fatalf("short phone = %q", got)
	}
}

type fakeDocumentReader struct{}

func (fakeDocumentReader) ReadFullDocument(_ context.Context, _, _ string) (string, error) {
	return "ID-CARD-1234567890", nil
}

type fakePermissionChecker struct{ allowed bool }

func (f fakePermissionChecker) HasPermission(_ context.Context, _, permission string) bool {
	return f.allowed && permission == PermissionKYCFull
}

type fakeOTPVerifier struct{ validOTP string }

func (f fakeOTPVerifier) VerifyOTP(_ context.Context, _, otp string) bool {
	return otp != "" && otp == f.validOTP
}

func TestFullDocumentRequiresPermissionAndOTPWithAudit(t *testing.T) {
	env := setupW61(t)
	ctx := context.Background()
	service, err := NewUserService(env.pool, env.schema, env.config,
		WithDocumentAccess(fakeDocumentReader{}, fakePermissionChecker{allowed: false}, fakeOTPVerifier{validOTP: "123456"}),
		WithNotifier(&recordingNotifier{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReadFullDocument(ctx, "tenant-a", "agent-1", "doc-1", "123456"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing permission err=%v, want ErrForbidden", err)
	}

	allowed, err := NewUserService(env.pool, env.schema, env.config,
		WithDocumentAccess(fakeDocumentReader{}, fakePermissionChecker{allowed: true}, fakeOTPVerifier{validOTP: "123456"}),
		WithNotifier(&recordingNotifier{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := allowed.ReadFullDocument(ctx, "tenant-a", "agent-1", "doc-1", "wrong"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong OTP err=%v, want ErrForbidden", err)
	}
	doc, err := allowed.ReadFullDocument(ctx, "tenant-a", "agent-1", "doc-1", "123456")
	if err != nil || doc != "ID-CARD-1234567890" {
		t.Fatalf("document=%q err=%v", doc, err)
	}
	var count int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM support_access_logs WHERE tenant_id=$1 AND action='full_document_read'`,
		"tenant-a").Scan(&count); err != nil || count != 3 {
		t.Fatalf("audit rows=%d err=%v", count, err)
	}
}

func TestBatchRateLimiterAndExportAlert(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	limiter := NewBatchRateLimiter(2, time.Minute)
	if !limiter.Allow("agent-1", now) || !limiter.Allow("agent-1", now.Add(time.Second)) || limiter.Allow("agent-1", now.Add(2*time.Second)) {
		t.Fatal("batch rate limiter did not enforce limit")
	}
	if !limiter.Allow("agent-2", now) {
		t.Fatal("rate limiter must isolate actors")
	}

	env := setupW61(t)
	notifier := &recordingNotifier{}
	service, err := NewUserService(env.pool, env.schema, env.config, WithNotifier(notifier))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := service.RecordExport(ctx, "tenant-a", "agent-1", 100); err != nil {
		t.Fatal(err)
	}
	if len(notifier.topics) != 0 {
		t.Fatalf("small export must not alert: %v", notifier.topics)
	}
	if err := service.RecordExport(ctx, "tenant-a", "agent-1", 20000); err != nil {
		t.Fatal(err)
	}
	if len(notifier.topics) != 1 || notifier.topics[0] != "abnormal_export" {
		t.Fatalf("export alert missing: %v", notifier.topics)
	}
}
