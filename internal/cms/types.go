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

// Violation is a domain error with an admin-facing code and HTTP status.
type Violation struct {
	Code       string
	HTTPStatus int
	Detail     string
}

func (v *Violation) Error() string { return v.Code + ": " + v.Detail }

// LegalDocumentInput creates a new legal document version.
type LegalDocumentInput struct {
	TenantID    string    `json:"tenant_id"`
	Kind        LegalKind `json:"kind"`
	Locale      string    `json:"locale"`
	Version     string    `json:"version"`
	BodyMD      string    `json:"body_md"`
	EffectiveAt time.Time `json:"effective_at"`
}

// LegalDocument is the stored legal doc row.
type LegalDocument struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Kind        LegalKind  `json:"kind"`
	Locale      string     `json:"locale"`
	Version     string     `json:"version"`
	BodyMD      string     `json:"body_md"`
	EffectiveAt time.Time  `json:"effective_at"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
}

// ConsentInput records a user's acceptance of a legal version (append-only).
type ConsentInput struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	DocID    string `json:"doc_id"`
	Version  string `json:"version"`
	IP       string `json:"ip"`
	UA       string `json:"ua"`
}

type LicenseInfo struct {
	Number    string `json:"number"`
	Regulator string `json:"regulator"`
	CertURL   string `json:"cert_url"`
	Active    bool   `json:"active"`
}

// ---- W58 content types ----

type ContentInput struct {
	TenantID  string                     `json:"tenant_id"`
	Type      ContentType                `json:"type"`
	Slot      string                     `json:"slot"`
	Priority  int                        `json:"priority"`
	Weight    int                        `json:"weight"`
	Audience  json.RawMessage            `json:"audience"`
	Schedule  json.RawMessage            `json:"schedule"`
	Locales   map[string]json.RawMessage `json:"locales"`
	CreatedBy string                     `json:"created_by"`
}

// ContentVersion is one locale's published payload snapshot.

type ContentVersion struct {
	ContentID string          `json:"content_id"`
	Version   int             `json:"version"`
	Locale    string          `json:"locale"`
	Payload   json.RawMessage `json:"payload"`
	Status    int16           `json:"status"`
	CreatedAt time.Time       `json:"created_at"`
}

// DeliveryContext carries the 10-dimension server-side targeting inputs.

type DeliveryContext struct {
	TenantID   string   `json:"tenant_id"`
	UserID     string   `json:"user_id"`
	Locale     string   `json:"locale"`
	Region     string   `json:"region"`
	Channel    string   `json:"channel"`
	IsNew      bool     `json:"is_new"`
	VipLevel   int      `json:"vip_level"`
	Tags       []string `json:"tags"`
	Device     string   `json:"device"`
	Platform   string   `json:"platform"`
	AppVersion string   `json:"app_version"`
}

// DeliveryItem is one filtered, ordered content item for a slot.

type DeliveryItem struct {
	ContentID string          `json:"content_id"`
	Type      ContentType     `json:"type"`
	Version   int             `json:"version"`
	Payload   json.RawMessage `json:"payload"`
	Priority  int             `json:"priority"`
	Weight    int             `json:"weight"`
}

// ImpressionEvent is CMS-013/016 telemetry input.

type ImpressionEvent struct {
	TenantID  string `json:"tenant_id"`
	UserID    string `json:"user_id"`
	ContentID string `json:"content_id"`
	Action    string `json:"action"`
	DeviceID  string `json:"device_id"`
	Page      string `json:"page"`
	Module    string `json:"module"`
}
