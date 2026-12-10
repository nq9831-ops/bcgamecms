package cms

import (
	"context"
	"strings"
	"time"
)

// RecordImpression enforces popup frequency control and records CMS-013/016
// telemetry with same-user/same-content/same-day dedupe via content_impressions.
// It returns false when the action is suppressed (daily limit reached or a
// popup is in snooze), true when recorded.
func (s *Store) RecordImpression(ctx context.Context, ev ImpressionEvent) (bool, error) {
	if ev.TenantID == "" || ev.UserID == "" || ev.ContentID == "" {
		return false, &Violation{Code: "CMS_IMPRESSION_INVALID", HTTPStatus: 422, Detail: "tenant/user/content required"}
	}
	switch ev.Action {
	case "impression", "click", "close":
	default:
		return false, &Violation{Code: "CMS_IMPRESSION_INVALID", HTTPStatus: 422, Detail: "invalid action"}
	}
	day := time.Now().UTC().Format("2006-01-02")

	// Snooze window (CMS-013 close → N days silence).
	if ev.Action == "impression" {
		var until time.Time
		err := s.pool.QueryRow(ctx, `SELECT snoozed_until FROM content_snooze
			WHERE tenant_id=$1 AND user_id=$2 AND content_id=$3`, ev.TenantID, ev.UserID, ev.ContentID).Scan(&until)
		if err == nil && time.Now().UTC().Before(until) {
			return false, nil
		}
		// daily cap on impressions for popup-like content (content type not on
		// this table; the cap is applied uniformly and is conservative).
		var count int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM content_impressions
			WHERE tenant_id=$1 AND user_id=$2 AND action='impression' AND day=$3`,
			ev.TenantID, ev.UserID, day).Scan(&count); err != nil {
			return false, err
		}
		if count >= s.cfg.PopupDailyLimit {
			return false, nil
		}
	}
	if ev.Action == "close" {
		until := time.Now().UTC().Add(time.Duration(s.cfg.PopupSnoozeDays) * 24 * time.Hour)
		if _, err := s.pool.Exec(ctx, `INSERT INTO content_snooze (tenant_id,user_id,content_id,snoozed_until)
			VALUES ($1,$2,$3,$4) ON CONFLICT (tenant_id,user_id,content_id)
			DO UPDATE SET snoozed_until=EXCLUDED.snoozed_until`,
			ev.TenantID, ev.UserID, ev.ContentID, until); err != nil {
			return false, err
		}
	}

	// dedupe insert (unique on tenant/user/content/action/day)
	tag, err := s.pool.Exec(ctx, `INSERT INTO content_impressions
		(tenant_id,user_id,content_id,action,day) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id,user_id,content_id,action,day) DO NOTHING`,
		ev.TenantID, ev.UserID, ev.ContentID, ev.Action, day)
	if err != nil {
		return false, err
	}

	// CMS-016 telemetry to W0 ODS. Best-effort: a telemetry failure never
	// breaks the user-facing request.
	if s.ods != nil && tag.RowsAffected() > 0 {
		_ = s.ods.Emit(ctx, ev.TenantID, "cms_content_"+ev.Action, ev.UserID, ev.DeviceID,
			ev.Page, ev.Module, map[string]any{"content_id": ev.ContentID, "action": ev.Action})
	}
	return tag.RowsAffected() > 0, nil
}

// CheckJumpURL enforces the CMS-013 jump whitelist:站内路由白名单 + 外链二次
// 确认（由调用方弹确认），javascript:/data: 等非法 scheme 直接拒绝。
func (s *Store) CheckJumpURL(raw string, allowedPrefixes []string) error {
	u := strings.TrimSpace(raw)
	if u == "" {
		return nil
	}
	lower := strings.ToLower(u)
	for _, bad := range []string{"javascript:", "data:", "vbscript:", "file:"} {
		if strings.HasPrefix(lower, bad) {
			return &Violation{Code: "CMS_JUMP_REJECTED", HTTPStatus: 422, Detail: "unsafe scheme"}
		}
	}
	if strings.HasPrefix(u, "/") {
		// internal route: must match a whitelist prefix when one is configured
		if len(allowedPrefixes) > 0 {
			for _, p := range allowedPrefixes {
				if strings.HasPrefix(u, p) {
					return nil
				}
			}
			return &Violation{Code: "CMS_JUMP_REJECTED", HTTPStatus: 422, Detail: "route not whitelisted"}
		}
		return nil
	}
	// external link: allowed, but caller must require confirmation.
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return &Violation{Code: "CMS_JUMP_REJECTED", HTTPStatus: 422, Detail: "invalid URL"}
	}
	return nil
}
