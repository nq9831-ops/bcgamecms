package lobby

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"bcgame/internal/cms"
)

// CMSBannerSlot is the single CMS slot used for the home lobby carousel.
const CMSBannerSlot = "home.banner"

// BannerProvider supplies banners from an alternative source. The gateway
// injects one only when the CMS rollout is explicitly enabled; without it the
// store keeps reading the legacy lobby_banners table.
type BannerProvider interface {
	ListBanners(ctx context.Context, tenantID string, now time.Time) ([]Banner, error)
}

// CMSBannerDeliverer is the subset of cms.Store required by the CMS banner
// source. Keeping it narrow lets tests and future wiring inject either the
// real store or a lightweight double.
type CMSBannerDeliverer interface {
	DeliverCached(ctx context.Context, slot string, d cms.DeliveryContext) ([]cms.DeliveryItem, error)
}

type cmsBannerProvider struct {
	deliverer CMSBannerDeliverer
	locale    string
}

// NewCMSBannerProvider adapts a CMS delivery store to the lobby banner source.
// The locale selects the primary payload language; CMS still applies its own
// configured fallback locale.
func NewCMSBannerProvider(deliverer CMSBannerDeliverer, locale string) BannerProvider {
	if strings.TrimSpace(locale) == "" {
		locale = "zh-CN"
	}
	return &cmsBannerProvider{deliverer: deliverer, locale: locale}
}

func (p *cmsBannerProvider) ListBanners(ctx context.Context, tenantID string, _ time.Time) ([]Banner, error) {
	if p == nil || p.deliverer == nil {
		return nil, ErrBannerProviderUnavailable
	}
	items, err := p.deliverer.DeliverCached(ctx, CMSBannerSlot, cms.DeliveryContext{
		TenantID: tenantID,
		Locale:   p.locale,
	})
	if err != nil {
		return nil, err
	}
	banners := make([]Banner, 0, len(items))
	for _, item := range items {
		banner, ok := bannerFromDeliveryItem(item)
		if !ok {
			continue
		}
		banner.Sort = len(banners)
		banners = append(banners, banner)
	}
	return banners, nil
}

type cmsBannerBlock struct {
	Type  string `json:"type"`
	Value string `json:"value"`
	Text  string `json:"text"`
	URL   string `json:"url"`
	Src   string `json:"src"`
	Href  string `json:"href"`
}

// bannerFromDeliveryItem maps one CMS delivery item to the legacy Banner
// shape. CMS payloads are block lists; a few legacy deployments store flat
// title/image_url/link fields, so both forms are accepted. Items without a
// usable title are skipped instead of rendering an empty carousel slide.
func bannerFromDeliveryItem(item cms.DeliveryItem) (Banner, bool) {
	if item.Type != cms.TypeBanner {
		return Banner{}, false
	}
	var payload struct {
		Title    string           `json:"title"`
		ImageURL string           `json:"image_url"`
		Link     string           `json:"link"`
		LinkURL  string           `json:"link_url"`
		Blocks   []cmsBannerBlock `json:"blocks"`
	}
	if err := json.Unmarshal(item.Payload, &payload); err != nil {
		return Banner{}, false
	}
	title := strings.TrimSpace(payload.Title)
	imageURL := strings.TrimSpace(payload.ImageURL)
	link := strings.TrimSpace(firstNonEmpty(payload.Link, payload.LinkURL))
	for _, block := range payload.Blocks {
		switch block.Type {
		case "text", "heading":
			if title == "" {
				title = strings.TrimSpace(firstNonEmpty(block.Value, block.Text))
			}
		case "image":
			if imageURL == "" {
				imageURL = strings.TrimSpace(firstNonEmpty(block.URL, block.Src))
			}
		case "button", "link":
			if link == "" {
				link = strings.TrimSpace(firstNonEmpty(block.URL, block.Href))
			}
		}
	}
	if title == "" {
		return Banner{}, false
	}
	if link == "" {
		link = "#"
	}
	return Banner{ID: item.ContentID, Title: title, ImageURL: imageURL, LinkURL: link}, true
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
