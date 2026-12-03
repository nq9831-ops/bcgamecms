package cms

import (
	"encoding/json"
	"time"
)

type ContentType string

const (
	TypeBanner       ContentType = "banner"
	TypeAnnouncement ContentType = "announcement"
	TypePopup        ContentType = "popup"
	TypePlacement    ContentType = "placement"
	TypeLanding      ContentType = "landing"
	TypeLegal        ContentType = "legal"
)

type ContentStatus int16

const (
	ContentDraft         ContentStatus = 1
	ContentPendingReview ContentStatus = 2
	ContentScheduled     ContentStatus = 3
	ContentPublished     ContentStatus = 4
	ContentOffline       ContentStatus = 5
	ContentExpired       ContentStatus = 6
)

type LegalKind string

const (
	LegalTerms       LegalKind = "terms"
	LegalPrivacy     LegalKind = "privacy"
	LegalResponsible LegalKind = "rg"
	LegalLicense     LegalKind = "license"
)

type Content struct {
	ID             string          `json:"id"`
	TenantID       string          `json:"tenant_id"`
	Type           ContentType     `json:"type"`
	Slot           string          `json:"slot"`
	Status         ContentStatus   `json:"status"`
	Priority       int             `json:"priority"`
	Weight         int             `json:"weight"`
	Audience       json.RawMessage `json:"audience"`
	Schedule       json.RawMessage `json:"schedule"`
	CurrentVersion int             `json:"current_version"`
	CreatedBy      string          `json:"created_by"`
	ApprovedAt     *time.Time      `json:"approved_at"`
	CreatedAt      time.Time       `json:"created_at"`
}

type Config struct {
	Schema          string
	CacheTTL        time.Duration
	PopupDailyLimit int
	PopupSnoozeDays int
	AnnouncementMax int
	MediaMaxBytes   int64
	FallbackLocale  string
	GrayPercent     int
	ConsentRequired bool
}
