package support

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

func (u *UserService) handleSearchFAQ(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 100")
			return
		}
		limit = parsed
	}
	query := r.URL.Query()
	result, err := u.SearchFAQ(r.Context(), identity.TenantID, normalizeLocale(query.Get("locale")),
		query.Get("q"), query.Get("category"), limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if result.RecommendTicket {
		result.Notice = "no FAQ matched; create a support ticket"
	}
	writeJSON(w, http.StatusOK, result)
}

// UpsertFAQ stores locale maps verbatim so each locale can be resolved at
// read time without a schema change.
func (u *UserService) UpsertFAQ(ctx context.Context, tenantID string, input FAQInput) (FAQArticle, error) {
	var article FAQArticle
	tenantID = strings.TrimSpace(tenantID)
	input.Slug, input.Category = strings.TrimSpace(input.Slug), strings.TrimSpace(input.Category)
	if tenantID == "" || input.Slug == "" || input.Category == "" || len(input.TitleI18n) == 0 || len(input.BodyI18n) == 0 {
		return article, ErrInvalidInput
	}
	if input.Status != FAQStatusDraft && input.Status != FAQStatusActive && input.Status != FAQStatusExpired {
		return article, ErrInvalidInput
	}
	titles, err := json.Marshal(input.TitleI18n)
	if err != nil {
		return article, ErrInvalidInput
	}
	bodies, err := json.Marshal(input.BodyI18n)
	if err != nil {
		return article, ErrInvalidInput
	}
	published := input.PublishedAt
	if published == nil && input.Status == FAQStatusActive {
		now := time.Now().UTC()
		published = &now
	}
	_, err = u.pool.Exec(ctx, `INSERT INTO `+u.table("faq_articles")+`
		(id, tenant_id, category, slug, title_i18n, body_i18n, keywords, status, published_at, expires_at, sort_order)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (tenant_id, slug) DO UPDATE SET
			category=EXCLUDED.category, title_i18n=EXCLUDED.title_i18n, body_i18n=EXCLUDED.body_i18n,
			keywords=EXCLUDED.keywords, status=EXCLUDED.status, published_at=EXCLUDED.published_at,
			expires_at=EXCLUDED.expires_at, sort_order=EXCLUDED.sort_order`,
		"F"+ulid.Make().String(), tenantID, input.Category, input.Slug, titles, bodies, input.Keywords,
		input.Status, published, input.ExpiresAt, input.SortOrder)
	if err != nil {
		return article, err
	}
	article, err = u.faqBySlug(ctx, tenantID, input.Slug)
	return article, err
}

func (u *UserService) faqBySlug(ctx context.Context, tenantID, slug string) (FAQArticle, error) {
	row := u.pool.QueryRow(ctx, `SELECT id, tenant_id, category, slug, title_i18n, body_i18n,
		keywords, status, published_at, expires_at, sort_order FROM `+u.table("faq_articles")+
		` WHERE tenant_id=$1 AND slug=$2`, tenantID, slug)
	return scanFAQArticle(row)
}

func scanFAQArticle(row rowScanner) (FAQArticle, error) {
	var article FAQArticle
	var titleJSON, bodyJSON []byte
	err := row.Scan(&article.ID, &article.TenantID, &article.Category, &article.Slug,
		&titleJSON, &bodyJSON, &article.Keywords, &article.Status,
		&article.PublishedAt, &article.ExpiresAt, &article.SortOrder)
	if err != nil {
		return article, err
	}
	if err := json.Unmarshal(titleJSON, &article.TitleI18n); err != nil {
		return article, err
	}
	if err := json.Unmarshal(bodyJSON, &article.BodyI18n); err != nil {
		return article, err
	}
	return article, nil
}

func (u *UserService) expandTerms(query string) []string {
	raw := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	terms := make([]string, 0, len(raw)*3)
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(strings.ToLower(value))
		if value != "" && !seen[value] {
			seen[value] = true
			terms = append(terms, value)
		}
	}
	for _, term := range raw {
		add(term)
		for canonical, synonyms := range u.config.Synonyms {
			if strings.EqualFold(term, canonical) {
				add(canonical)
				for _, synonym := range synonyms {
					add(synonym)
				}
				continue
			}
			for _, synonym := range synonyms {
				if strings.EqualFold(term, synonym) {
					add(canonical)
					add(synonym)
				}
			}
		}
	}
	return terms
}

func faqMatches(article FAQArticle, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	haystack := []string{strings.ToLower(article.Title), strings.ToLower(article.Body)}
	for _, keyword := range article.Keywords {
		haystack = append(haystack, strings.ToLower(keyword))
	}
	for _, term := range terms {
		for _, value := range haystack {
			if strings.Contains(value, term) {
				return true
			}
		}
	}
	return false
}

// SearchFAQ only returns active, published, non-expired articles. Missing
// locales fall back through language prefix and en-US.
func (u *UserService) SearchFAQ(ctx context.Context, tenantID, locale, query, category string, limit int) (FAQSearchResult, error) {
	var result FAQSearchResult
	result.Items = make([]FAQArticle, 0)
	if tenantID == "" || limit < 1 || limit > 100 {
		return result, ErrInvalidInput
	}
	locale = normalizeLocale(locale)
	now := time.Now().UTC()
	sql := `SELECT id, tenant_id, category, slug, title_i18n, body_i18n,
		keywords, status, published_at, expires_at, sort_order FROM ` + u.table("faq_articles") + `
		WHERE tenant_id=$1 AND status=$2 AND published_at <= $3
			AND (expires_at IS NULL OR expires_at > $3)`
	args := []any{tenantID, FAQStatusActive, now}
	if strings.TrimSpace(category) != "" {
		args = append(args, strings.TrimSpace(category))
		sql += ` AND category=$` + strconv.Itoa(len(args))
	}
	sql += ` ORDER BY sort_order ASC, slug ASC`
	rows, err := u.pool.Query(ctx, sql, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	terms := u.expandTerms(query)
	for rows.Next() {
		article, err := scanFAQArticle(rows)
		if err != nil {
			return result, err
		}
		title, resolvedLocale := localizedValue(article.TitleI18n, locale)
		body, _ := localizedValue(article.BodyI18n, locale)
		article.Title, article.Body, article.Locale = title, body, resolvedLocale
		if faqMatches(article, terms) {
			result.Items = append(result.Items, article)
			if len(result.Items) >= limit {
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if len(result.Items) == 0 {
		result.RecommendTicket = true
	}
	return result, nil
}

// ExpireFAQ drives automatic offline from a scheduler job.
func (u *UserService) ExpireFAQ(ctx context.Context, now time.Time) (int64, error) {
	tag, err := u.pool.Exec(ctx, `UPDATE `+u.table("faq_articles")+`
		SET status=$1 WHERE status=$2 AND (expires_at <= $3 OR published_at > $3)`,
		FAQStatusExpired, FAQStatusActive, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
