package cms

import (
	"context"
	"sync"
	"time"
)

// Placement binds content to a fixed slot code with an order and time window.
type Placement struct {
	ID        string     `json:"id"`
	TenantID  string     `json:"tenant_id"`
	Slot      string     `json:"slot"`
	ContentID string     `json:"content_id"`
	SortOrder int        `json:"sort_order"`
	StartAt   *time.Time `json:"start_at,omitempty"`
	EndAt     *time.Time `json:"end_at,omitempty"`
}

// cache is an in-process TTL cache for delivery results (CMS-014). Server-side
// only — no CDN. Publishing/offline invalidates by tenant+slot.
type deliveryCache struct {
	mu   sync.RWMutex
	data map[string]cacheEntry
}
type cacheEntry struct {
	items   []DeliveryItem
	expires time.Time
}

var scCache = &deliveryCache{data: map[string]cacheEntry{}}

func cacheKey(tenantID, slot string, d DeliveryContext) string {
	return tenantID + "|" + slot + "|" + d.Locale + "|" + d.Region + "|" + d.Channel + "|" + d.Device + "|" + d.UserID
}

// DeliverCached wraps Deliver with a TTL cache and explicit invalidation.
func (s *Store) DeliverCached(ctx context.Context, slot string, d DeliveryContext) ([]DeliveryItem, error) {
	key := cacheKey(d.TenantID, slot, d)
	scCache.mu.RLock()
	entry, ok := scCache.data[key]
	scCache.mu.RUnlock()
	if ok && time.Now().Before(entry.expires) {
		return entry.items, nil
	}
	items, err := s.Deliver(ctx, slot, d)
	if err != nil {
		return nil, err
	}
	scCache.mu.Lock()
	scCache.data[key] = cacheEntry{items: items, expires: time.Now().Add(s.cfg.CacheTTL)}
	scCache.mu.Unlock()
	return items, nil
}

// InvalidateCache drops cached deliveries for a tenant (called on publish/
// offline/rollback so changes take effect within one TTL, CMS-014).
func (s *Store) InvalidateCache(tenantID string) {
	scCache.mu.Lock()
	defer scCache.mu.Unlock()
	for key := range scCache.data {
		if len(key) >= len(tenantID)+1 && key[:len(tenantID)] == tenantID && key[len(tenantID)] == '|' {
			delete(scCache.data, key)
		}
	}
}

// ListPlacements returns active placements for a slot.
func (s *Store) ListPlacements(ctx context.Context, tenantID, slot string) ([]Placement, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,tenant_id,slot,content_id,sort_order,start_at,end_at
		FROM placements WHERE tenant_id=$1 AND slot=$2 ORDER BY sort_order`, tenantID, slot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Placement
	for rows.Next() {
		var p Placement
		if err := rows.Scan(&p.ID, &p.TenantID, &p.Slot, &p.ContentID, &p.SortOrder, &p.StartAt, &p.EndAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if out == nil {
		out = []Placement{}
	}
	return out, rows.Err()
}
