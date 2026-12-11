package lobby

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound indicates a missing or inactive game in the requested tenant.
var ErrNotFound = errors.New("lobby: not found")

// ErrBannerProviderUnavailable means CMS banner delivery was requested but no
// provider was injected. It fail-closes instead of silently serving legacy data.
var ErrBannerProviderUnavailable = errors.New("lobby: banner provider unavailable")

const defaultLimit = 50
const maxLimit = 200

// BannerSourceEnv selects the banner source. Only the exact value "cms"
// opts in; every other value (including unset) keeps the legacy behaviour.
const BannerSourceEnv = "LOBBY_BANNER_SOURCE"

// Store reads tenant-scoped lobby catalog data.
type Store struct {
	pool           *pgxpool.Pool
	bannerProvider BannerProvider
}

// NewStore creates a lobby store backed by pool. Banners still come from the
// legacy table until a provider is injected and the CMS source is opted into.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// NewStoreWithBannerProvider creates a store with an injectable banner source.
// The provider is consulted only when LOBBY_BANNER_SOURCE=cms.
func NewStoreWithBannerProvider(pool *pgxpool.Pool, provider BannerProvider) *Store {
	return &Store{pool: pool, bannerProvider: provider}
}

// SetBannerProvider installs (or clears, with nil) the CMS banner provider.
func (s *Store) SetBannerProvider(provider BannerProvider) {
	s.bannerProvider = provider
}

// Category is an active lobby category.
type Category struct {
	ID, Name string
	Sort     int
}

// Game is a lobby catalog entry.
type Game struct {
	ID, Name, Description, CoverURL, Provider, CategoryID string
	Status                                                int16
	Popularity                                            int64
	CreatedAt                                             time.Time
	IsNew                                                 bool
}

// Banner is a lobby banner with an optional display window.
type Banner struct {
	ID, Title, ImageURL, LinkURL string
	Sort                         int
	StartAt, EndAt               *time.Time
}

// GameFilter narrows a game catalog query.
type GameFilter struct {
	CategoryID, Search, Cursor string
	Limit                      int
}

// GamePage is a keyset-paginated game catalog result.
type GamePage struct {
	Items      []Game
	NextCursor string
	HasMore    bool
}

// ListCategories returns active categories ordered by sort and ID.
func (s *Store) ListCategories(ctx context.Context, tenantID string) ([]Category, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, sort FROM lobby_categories
		WHERE tenant_id=$1 AND status=1 ORDER BY sort, id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("lobby: list categories: %w", err)
	}
	defer rows.Close()
	items := make([]Category, 0)
	for rows.Next() {
		var item Category
		if err := rows.Scan(&item.ID, &item.Name, &item.Sort); err != nil {
			return nil, fmt.Errorf("lobby: scan category: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lobby: iterate categories: %w", err)
	}
	return items, nil
}

// ListGames returns active games ordered by descending popularity and ID.
func (s *Store) ListGames(ctx context.Context, tenantID string, f GameFilter) (GamePage, error) {
	page := GamePage{Items: make([]Game, 0)}
	args := []any{tenantID}
	where := `tenant_id=$1 AND status=1`
	if f.CategoryID != "" {
		args = append(args, f.CategoryID)
		where += fmt.Sprintf(" AND category_id=$%d", len(args))
	}
	if f.Search != "" {
		args = append(args, "%"+escapeLike(f.Search)+"%")
		where += fmt.Sprintf(" AND name ILIKE $%d ESCAPE '\\'", len(args))
	}
	if f.Cursor != "" {
		popularity, id, err := decodeGameCursor(f.Cursor)
		if err != nil {
			return page, err
		}
		args = append(args, popularity, id)
		where += fmt.Sprintf(" AND (popularity, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	limit := normalizeLimit(f.Limit)
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT id, name, description, cover_url, provider, category_id, status, popularity,
		created_at, created_at >= now()-interval '30 days'
		FROM lobby_games WHERE `+where+` ORDER BY popularity DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, fmt.Errorf("lobby: list games: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item Game
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.CoverURL, &item.Provider, &item.CategoryID, &item.Status, &item.Popularity, &item.CreatedAt, &item.IsNew); err != nil {
			return page, fmt.Errorf("lobby: scan game: %w", err)
		}
		item.CreatedAt = item.CreatedAt.UTC()
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("lobby: iterate games: %w", err)
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.Popularity, 10) + "|" + last.ID))
	}
	return page, nil
}

// GetGame returns an active game or ErrNotFound.
func (s *Store) GetGame(ctx context.Context, tenantID, gameID string) (Game, error) {
	var item Game
	err := s.pool.QueryRow(ctx, `SELECT id, name, description, cover_url, provider, category_id, status, popularity,
		created_at, created_at >= now()-interval '30 days'
		FROM lobby_games WHERE tenant_id=$1 AND id=$2 AND status=1`, tenantID, gameID).
		Scan(&item.ID, &item.Name, &item.Description, &item.CoverURL, &item.Provider, &item.CategoryID, &item.Status, &item.Popularity, &item.CreatedAt, &item.IsNew)
	if errors.Is(err, pgx.ErrNoRows) {
		return Game{}, ErrNotFound
	}
	if err != nil {
		return Game{}, fmt.Errorf("lobby: get game: %w", err)
	}
	item.CreatedAt = item.CreatedAt.UTC()
	return item, nil
}

// ListBanners returns active banners for the lobby. The CMS source is opt-in
// via LOBBY_BANNER_SOURCE=cms; all other values keep the legacy query so
// existing deployments see no change.
func (s *Store) ListBanners(ctx context.Context, tenantID string, now time.Time) ([]Banner, error) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(BannerSourceEnv)), "cms") {
		if s.bannerProvider == nil {
			return nil, ErrBannerProviderUnavailable
		}
		items, err := s.bannerProvider.ListBanners(ctx, tenantID, now)
		if err != nil {
			return nil, fmt.Errorf("lobby: cms banners: %w", err)
		}
		return items, nil
	}
	return s.listLegacyBanners(ctx, tenantID, now)
}

// listLegacyBanners returns active lobby_banners whose display window contains now.
func (s *Store) listLegacyBanners(ctx context.Context, tenantID string, now time.Time) ([]Banner, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, title, image_url, link_url, sort, start_at, end_at FROM lobby_banners
		WHERE tenant_id=$1 AND status=1 AND (start_at IS NULL OR start_at <= $2) AND (end_at IS NULL OR end_at >= $2)
		ORDER BY sort, id`, tenantID, now)
	if err != nil {
		return nil, fmt.Errorf("lobby: list banners: %w", err)
	}
	defer rows.Close()
	items := make([]Banner, 0)
	for rows.Next() {
		var item Banner
		var startAt, endAt *time.Time
		if err := rows.Scan(&item.ID, &item.Title, &item.ImageURL, &item.LinkURL, &item.Sort, &startAt, &endAt); err != nil {
			return nil, fmt.Errorf("lobby: scan banner: %w", err)
		}
		if startAt != nil {
			utc := startAt.UTC()
			item.StartAt = &utc
		}
		if endAt != nil {
			utc := endAt.UTC()
			item.EndAt = &utc
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lobby: iterate banners: %w", err)
	}
	return items, nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

func decodeGameCursor(cursor string) (int64, string, error) {
	data, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		// 兼容历史 StdEncoding 游标，避免部署后令在途分页失效。
		data, err = base64.StdEncoding.DecodeString(cursor)
	}
	if err != nil {
		return 0, "", fmt.Errorf("lobby: invalid cursor: %w", err)
	}
	parts := strings.SplitN(string(data), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return 0, "", errors.New("lobby: invalid cursor")
	}
	popularity, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, "", errors.New("lobby: invalid cursor")
	}
	return popularity, parts[1], nil
}
