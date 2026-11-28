package vip

import (
	"context"
	"errors"
	"testing"
)

func TestGetMemberReturnsScopedMemberAndNotFound(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	seedTiers(t, pool, "t2")
	ctx := context.Background()
	if _, err := NewStore(pool, "t1").EvaluateTier(ctx, "u1", 5000, "USD"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(pool, "t2").EvaluateTier(ctx, "u1", 1000); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(pool, "t1").GetMember(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID != "u1" || got.Level != 2 || got.TurnoverMinor != 5000 || got.Currency != "USD" {
		t.Fatalf("member=%+v", got)
	}
	if _, err := NewStore(pool, "t1").GetMember(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing member err=%v want ErrNotFound", err)
	}
	if _, err := NewStore(pool, "t1").GetMember(ctx, ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty user err=%v want ErrInvalidArgument", err)
	}
}

func TestListTiersOrdersByLevelAndPreservesBenefits(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	seedTiers(t, pool, "t2")
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE vip_tiers SET benefits='{"cashback":5,"priority":true}'::jsonb WHERE tenant_id='t1' AND level=1`); err != nil {
		t.Fatal(err)
	}
	tiers, err := NewStore(pool, "t1").ListTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tiers) != 3 {
		t.Fatalf("tiers=%+v", tiers)
	}
	for i, tier := range tiers {
		if tier.Level != int16(i) {
			t.Fatalf("tier %d level=%d", i, tier.Level)
		}
	}
	if tiers[0].Name != "普通" || tiers[0].MinTurnoverMinor != 0 || tiers[0].RebateBP != 0 {
		t.Fatalf("base tier=%+v", tiers[0])
	}
	if tiers[1].Name != "铜" || tiers[1].MinTurnoverMinor != 1000 || tiers[1].RebateBP != 500 {
		t.Fatalf("tier one=%+v", tiers[1])
	}
	if string(tiers[1].Benefits) != `{"cashback": 5, "priority": true}` {
		t.Fatalf("benefits=%s", tiers[1].Benefits)
	}
}

func TestListTiersReturnsEmptySlice(t *testing.T) {
	pool, _, _ := setupVIP(t)
	tiers, err := NewStore(pool, "t1").ListTiers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tiers == nil || len(tiers) != 0 {
		t.Fatalf("tiers=%#v want non-nil empty slice", tiers)
	}
}
