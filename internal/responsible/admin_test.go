package responsible

import (
	"context"
	"errors"
	"testing"
)

func TestAdminStatusReturnsPlayerSnapshot(t *testing.T) {
	env := newTestEnvNamed(t)
	svc, err := NewService(env.pool, env.gamePool, env.depositPool, Config{
		HelpResources: map[string][]HelpResource{
			"default": {{Label: "Default help", URL: "https://help.example.com"}},
			"CN":      {{Label: "CN help", URL: "https://cn.example.com"}},
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "CNY", KindDeposit, PeriodDay, int64Ptr(5000), "admin-1", adminTestIP); err != nil {
		t.Fatalf("AdminSetLimit: %v", err)
	}

	status, err := svc.AdminStatus(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("AdminStatus: %v", err)
	}
	if status.Currency != "CNY" {
		t.Fatalf("currency = %q, want CNY", status.Currency)
	}
	if len(status.Limits) != 1 || status.Limits[0].Kind != KindDeposit || status.Limits[0].Value != 5000 {
		t.Fatalf("limits = %+v, want the admin-set deposit limit", status.Limits)
	}
	if status.Restrictions == nil || status.Pending == nil || status.Reminders == nil || status.Help == nil {
		t.Fatalf("lists must marshal as arrays: %+v", status)
	}
	// The admin API does not resolve the player country, so help resources
	// fall back to the default region.
	if len(status.Help) != 1 || status.Help[0].Label != "Default help" {
		t.Fatalf("help = %+v, want the default region resource", status.Help)
	}

	if _, err := svc.AdminStatus(ctx, "", "u1", "CNY"); !errors.Is(err, ErrInvalidLimit) {
		t.Fatalf("blank tenant err = %v, want ErrInvalidLimit", err)
	}
	if _, err := svc.AdminStatus(ctx, "t1", "u1", ""); !errors.Is(err, ErrInvalidLimit) {
		t.Fatalf("blank currency err = %v, want ErrInvalidLimit", err)
	}
}
