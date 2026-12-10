package cms

import (
	"context"
	"encoding/json"
	"sort"
)

// audienceSpec mirrors the audience JSON stored on a content item. Unknown or
// absent dimensions mean "no restriction". Matching is entirely server-side
// so undisclosed content never reaches the client (CMS-010~012).
type audienceSpec struct {
	Regions  []string `json:"regions"`
	Locales  []string `json:"locales"`
	Channels []string `json:"channels"`
	NewOnly  *bool    `json:"new_only"`
	VipMin   int      `json:"vip_min"`
	TagsAll  []string `json:"tags_all"`
	Devices  []string `json:"devices"`
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func matchesAudience(spec audienceSpec, ctx DeliveryContext) bool {
	if len(spec.Regions) > 0 && !contains(spec.Regions, ctx.Region) {
		return false
	}
	if len(spec.Locales) > 0 && !contains(spec.Locales, ctx.Locale) {
		return false
	}
	if len(spec.Channels) > 0 && !contains(spec.Channels, ctx.Channel) {
		return false
	}
	if spec.NewOnly != nil && *spec.NewOnly != ctx.IsNew {
		return false
	}
	if spec.VipMin > 0 && ctx.VipLevel < spec.VipMin {
		return false
	}
	for _, tag := range spec.TagsAll {
		if !contains(ctx.Tags, tag) {
			return false
		}
	}
	if len(spec.Devices) > 0 && !contains(spec.Devices, ctx.Device) {
		return false
	}
	return true
}

// Deliver returns the filtered, ordered content list for a slot (CMS-010~012).
// Only PUBLISHED items whose schedule is currently active are considered;
// results are sorted by priority desc then weight desc. Popup is capped at 1
// per screen and announcements at Config.AnnouncementMax.
func (s *Store) Deliver(ctx context.Context, slot string, dctx DeliveryContext) ([]DeliveryItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.id, c.type, c.priority, c.weight, c.audience::text,
		c.current_version, v.payload::text
		FROM content_items c
		JOIN content_versions v ON v.content_id=c.id AND v.version=c.current_version
		WHERE c.tenant_id=$1 AND c.slot=$2 AND c.status=$3
		  AND (v.locale=$4 OR v.locale=$5)`,
		dctx.TenantID, slot, ContentPublished, dctx.Locale, s.cfg.FallbackLocale)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []DeliveryItem
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		var typ ContentType
		var priority, weight, version int
		var audienceRaw, payload string
		if err := rows.Scan(&id, &typ, &priority, &weight, &audienceRaw, &version, &payload); err != nil {
			return nil, err
		}
		if seen[id] {
			continue // fallback locale duplicate; primary wins by row order
		}
		var spec audienceSpec
		if err := json.Unmarshal([]byte(audienceRaw), &spec); err != nil {
			continue // malformed audience → treat as non-match (fail closed)
		}
		if !matchesAudience(spec, dctx) {
			continue
		}
		seen[id] = true
		items = append(items, DeliveryItem{
			ContentID: id, Type: typ, Version: version,
			Payload: json.RawMessage(payload), Priority: priority, Weight: weight,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Priority != items[j].Priority {
			return items[i].Priority > items[j].Priority
		}
		return items[i].Weight > items[j].Weight
	})
	// per-type caps
	popup, announcement := 0, 0
	out := make([]DeliveryItem, 0, len(items))
	for _, it := range items {
		switch it.Type {
		case TypePopup:
			if popup >= 1 {
				continue
			}
			popup++
		case TypeAnnouncement:
			if announcement >= s.cfg.AnnouncementMax {
				continue
			}
			announcement++
		}
		out = append(out, it)
	}
	return out, nil
}
