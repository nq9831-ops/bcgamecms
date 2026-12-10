package cms

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

type fakeReview struct {
	mu       sync.Mutex
	approved bool
}

func (r *fakeReview) Approved(ctx context.Context, tenantID, objectType, objectID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.approved, nil
}

type fakeODS struct {
	mu    sync.Mutex
	count int
}

func (o *fakeODS) Emit(ctx context.Context, tenantID, eventName, userID, deviceID, page, module string, attrs map[string]any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.count++
	return nil
}

func cmsStore(t *testing.T) (*Store, *fakeReview, *fakeODS) {
	t.Helper()
	pool, schema := newTestEnv(t)
	cfg := DefaultConfig()
	cfg.Schema = schema
	s, err := NewStore(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rev := &fakeReview{}
	ods := &fakeODS{}
	s.WithReviewChecker(rev).WithODSSink(ods)
	return s, rev, ods
}

func payload(blocks string) json.RawMessage {
	return json.RawMessage(`{"blocks":` + blocks + `}`)
}

func TestValidatePayloadRejectsXSSAndUnknownBlocks(t *testing.T) {
	if err := validatePayload(payload(`[{"type":"text","value":"hello"}]`)); err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}
	if err := validatePayload(payload(`[{"type":"html","value":"x"}]`)); err == nil {
		t.Fatal("unknown block must be rejected")
	}
	if err := validatePayload(payload(`[{"type":"text","value":"<script>alert(1)</script>"}]`)); err == nil {
		t.Fatal("script must be rejected")
	}
	if err := validatePayload(payload(`[{"type":"button","url":"javascript:alert(1)"}]`)); err == nil {
		t.Fatal("javascript URL must be rejected")
	}
}

func TestContentStateMachineAndReviewGate(t *testing.T) {
	s, rev, _ := cmsStore(t)
	ctx := context.Background()
	c, err := s.CreateContent(ctx, ContentInput{
		TenantID: "t1", Type: TypeBanner, Slot: "home.banner", CreatedBy: "ops",
		Locales: map[string]json.RawMessage{
			"en-US": payload(`[{"type":"text","value":"hi"}]`),
			"zh-CN": payload(`[{"type":"text","value":"你好"}]`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != ContentDraft || c.CurrentVersion != 1 {
		t.Fatalf("bad draft: %+v", c)
	}
	// publish before review → rejected
	if _, err := s.SubmitForReview(ctx, "t1", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, "t1", c.ID, "ops"); err == nil {
		t.Fatal("unreviewed content must not publish")
	}
	rev.approved = true
	c, err = s.Publish(ctx, "t1", c.ID, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != ContentPublished || c.CurrentVersion != 2 {
		t.Fatalf("bad published: %+v", c)
	}
	// rollback creates v3, not mutating v2
	c, err = s.Rollback(ctx, "t1", c.ID, "ops", 1)
	if err != nil {
		t.Fatal(err)
	}
	if c.CurrentVersion != 3 {
		t.Fatalf("rollback version=%d want 3", c.CurrentVersion)
	}
	versions, err := s.Versions(ctx, "t1", c.ID)
	if err != nil || len(versions) != 6 { // 2 locales × 3 versions
		t.Fatalf("versions=%d err=%v", len(versions), err)
	}
}

func TestPublishRequiresAllLocales(t *testing.T) {
	s, rev, _ := cmsStore(t)
	ctx := context.Background()
	rev.approved = true
	c, err := s.CreateContent(ctx, ContentInput{
		TenantID: "t1", Type: TypeLanding, CreatedBy: "ops",
		Locales: map[string]json.RawMessage{"en-US": payload(`[{"type":"text","value":"hi"}]`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// inject an empty extra locale version to simulate incomplete locale set
	if _, err := s.pool.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status)
		VALUES ($1,1,'zh-CN','{}'::jsonb,1)`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitForReview(ctx, "t1", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, "t1", c.ID, "ops"); err == nil {
		t.Fatal("incomplete locales must block publish")
	}
}

func TestDeliveryTargetingAndCaps(t *testing.T) {
	s, rev, _ := cmsStore(t)
	ctx := context.Background()
	rev.approved = true
	// two popups + one announcement for the slot
	for i, typ := range []ContentType{TypePopup, TypePopup, TypeAnnouncement} {
		c, err := s.CreateContent(ctx, ContentInput{
			TenantID: "t1", Type: typ, Slot: "home.banner", CreatedBy: "ops", Priority: 100 - i,
			Audience: json.RawMessage(`{"vip_min":5}`),
			Locales:  map[string]json.RawMessage{"en-US": payload(`[{"type":"text","value":"hi"}]`)},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.SubmitForReview(ctx, "t1", c.ID)
		s.Publish(ctx, "t1", c.ID, "ops")
	}
	d := DeliveryContext{TenantID: "t1", Locale: "en-US", VipLevel: 10}
	items, err := s.Deliver(ctx, "home.banner", d)
	if err != nil {
		t.Fatal(err)
	}
	popups := 0
	for _, it := range items {
		if it.Type == TypePopup {
			popups++
		}
	}
	if popups != 1 {
		t.Fatalf("popups=%d want 1 (cap), items=%d", popups, len(items))
	}
	// low VIP does not match audience
	d.VipLevel = 1
	items, err = s.Deliver(ctx, "home.banner", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unauthorized content leaked: %d items", len(items))
	}
}

func TestImpressionDedupeSnoozeAndODS(t *testing.T) {
	s, _, ods := cmsStore(t)
	ctx := context.Background()
	ev := ImpressionEvent{TenantID: "t1", UserID: "u1", ContentID: "c1", Action: "impression", DeviceID: "d1", Page: "home", Module: "banner"}
	first, err := s.RecordImpression(ctx, ev)
	if err != nil || !first {
		t.Fatalf("first impression failed: %v %v", first, err)
	}
	dup, err := s.RecordImpression(ctx, ev)
	if err != nil || dup {
		t.Fatalf("duplicate should be suppressed: %v %v", dup, err)
	}
	if ods.count != 1 {
		t.Fatalf("ODS emits=%d want 1", ods.count)
	}
	// close → snooze suppresses subsequent impressions
	if _, err := s.RecordImpression(ctx, ImpressionEvent{TenantID: "t1", UserID: "u1", ContentID: "c1", Action: "close"}); err != nil {
		t.Fatal(err)
	}
	suppressed, err := s.RecordImpression(ctx, ImpressionEvent{TenantID: "t1", UserID: "u1", ContentID: "c1", Action: "impression"})
	if err != nil || suppressed {
		t.Fatalf("snoozed impression should be suppressed: %v %v", suppressed, err)
	}
}

func TestJumpURLWhitelist(t *testing.T) {
	s, _, _ := cmsStore(t)
	if err := s.CheckJumpURL("javascript:alert(1)", nil); err == nil {
		t.Fatal("javascript must be rejected")
	}
	if err := s.CheckJumpURL("/admin/settings", []string{"/home"}); err == nil {
		t.Fatal("non-whitelisted route must be rejected")
	}
	if err := s.CheckJumpURL("/home/banner", []string{"/home"}); err != nil {
		t.Fatalf("whitelisted route rejected: %v", err)
	}
	if err := s.CheckJumpURL("https://example.com", nil); err != nil {
		t.Fatalf("external link should be allowed with confirm: %v", err)
	}
}

func TestApplyScheduled(t *testing.T) {
	s, rev, _ := cmsStore(t)
	ctx := context.Background()
	rev.approved = true
	c, err := s.CreateContent(ctx, ContentInput{
		TenantID: "t1", Type: TypeAnnouncement, Slot: "home.notice", CreatedBy: "ops",
		Schedule: json.RawMessage(`{"start_at":"2020-01-01T00:00:00Z","end_at":"2099-01-01T00:00:00Z"}`),
		Locales:  map[string]json.RawMessage{"en-US": payload(`[{"type":"text","value":"hi"}]`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.SubmitForReview(ctx, "t1", c.ID)
	// move to SCHEDULED for the job
	if _, err := s.pool.Exec(ctx, `UPDATE content_items SET status=3 WHERE id=$1`, c.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.ApplyScheduled(ctx, "t1")
	if err != nil || n != 1 {
		t.Fatalf("scheduled flip n=%d err=%v", n, err)
	}
	got, _ := s.GetContent(ctx, "t1", c.ID)
	if got.Status != ContentPublished {
		t.Fatalf("status=%d want published", got.Status)
	}
}
