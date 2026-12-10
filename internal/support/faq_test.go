package support

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestFAQMultilingualSearchSynonymsAndAutoOffline(t *testing.T) {
	env := setupW61(t)
	ctx := context.Background()
	tenant := "tenant-a"
	article, err := env.service.UpsertFAQ(ctx, tenant, FAQInput{
		Category: "deposit", Slug: "how-to-deposit",
		TitleI18n: map[string]string{"zh-CN": "如何充值", "en-US": "How to deposit"},
		BodyI18n:  map[string]string{"zh-CN": "充值步骤", "en-US": "Deposit steps"},
		Keywords:  []string{"充值"}, Status: 1, PublishedAt: w61TimePtr(time.Now().UTC().Add(-time.Hour)), SortOrder: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	zh := w61Decode[struct {
		Items []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Body  string `json:"body"`
		} `json:"items"`
		RecommendTicket bool `json:"recommend_ticket"`
	}](t, w61Request(t, env, apiIdentity(tenant, "user-1"), http.MethodGet, "/v1/faq?locale=zh-CN&q=%E5%AD%98%E6%AC%BE", nil))
	if len(zh.Items) != 1 || zh.Items[0].ID != article.ID || zh.Items[0].Title != "如何充值" || zh.Items[0].Body != "充值步骤" {
		t.Fatalf("zh search = %+v", zh)
	}
	en := w61Decode[struct {
		Items []struct {
			Title string `json:"title"`
		} `json:"items"`
	}](t, w61Request(t, env, apiIdentity(tenant, "user-1"), http.MethodGet, "/v1/faq?locale=en-US&q=deposit", nil))
	if len(en.Items) != 1 || en.Items[0].Title != "How to deposit" {
		t.Fatalf("en fallback = %+v", en)
	}

	empty := w61Decode[struct {
		Items           []struct{} `json:"items"`
		RecommendTicket bool       `json:"recommend_ticket"`
	}](t, w61Request(t, env, apiIdentity(tenant, "user-1"), http.MethodGet, "/v1/faq?locale=zh-CN&q=not-found", nil))
	if len(empty.Items) != 0 || !empty.RecommendTicket {
		t.Fatalf("no-result recommendation missing: %+v", empty)
	}

	if _, err := env.service.UpsertFAQ(ctx, tenant, FAQInput{
		Category: "promo", Slug: "expired-promo",
		TitleI18n: map[string]string{"zh-CN": "过期活动"},
		BodyI18n:  map[string]string{"zh-CN": "已结束"},
		Status:    1, PublishedAt: w61TimePtr(time.Now().UTC().Add(-2 * time.Hour)), ExpiresAt: w61TimePtr(time.Now().UTC().Add(-time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	expired, err := env.service.ExpireFAQ(ctx, time.Now().UTC())
	if err != nil || expired != 1 {
		t.Fatalf("expired=%d err=%v", expired, err)
	}
	var status int
	if err := env.pool.QueryRow(ctx, `SELECT status FROM faq_articles WHERE tenant_id=$1 AND slug=$2`, tenant, "expired-promo").Scan(&status); err != nil || status != FAQStatusExpired {
		t.Fatalf("expired article status=%d err=%v", status, err)
	}
	after := w61Decode[struct {
		Items []struct{} `json:"items"`
	}](t, w61Request(t, env, apiIdentity(tenant, "user-1"), http.MethodGet, "/v1/faq?locale=zh-CN&q=%E8%BF%87%E6%9C%9F", nil))
	if len(after.Items) != 0 {
		t.Fatalf("expired article still searchable: %+v", after)
	}
}
