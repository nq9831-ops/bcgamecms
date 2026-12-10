package report

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"bcgame/internal/api"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// telemetry-schema:start
// This JSON mirrors apps/web-h5/src/lib/telemetry/schema.json byte-for-byte in
// meaning. scripts/telemetry/validate-schema.mjs fails CI when they drift.
const telemetryServerSchema = `{
  "schema_version": 1,
  "required": [
    "event_id",
    "event_name",
    "schema_version",
    "device_id",
    "session_id",
    "ts_client",
    "page",
    "module",
    "platform",
    "app_version",
    "locale",
    "currency"
  ],
  "identity": {
    "one_of": ["user_id", "anon_id"]
  },
  "common_attributes": [
    "event_id",
    "event_name",
    "schema_version",
    "device_id",
    "session_id",
    "ts_client",
    "page",
    "module",
    "platform",
    "app_version",
    "locale",
    "currency",
    "user_id",
    "anon_id",
    "attributes"
  ],
  "server_only": ["ts_server", "trace_id", "source", "sampled"],
  "fund_events": ["bet_submit", "bet_success", "deposit_click", "withdraw_click"],
  "pii_keys": [
    "phone",
    "mobile",
    "email",
    "id_card",
    "id_number",
    "id_no",
    "passport",
    "real_name",
    "address",
    "bank_card",
    "card_no"
  ],
  "pii_patterns": [
    "\\b1[3-9][0-9]{9}\\b",
    "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}",
    "\\b[0-9]{17}[0-9Xx]\\b",
    "\\b[0-9]{16,19}\\b"
  ],
  "events": {
    "bet_submit": {
      "object": "bet",
      "action": "submit",
      "critical": true,
      "attributes": ["outcome", "amount_band", "product_id"]
    },
    "bet_success": {
      "object": "bet",
      "action": "success",
      "critical": true,
      "attributes": ["outcome", "amount_band", "product_id"]
    },
    "deposit_click": {
      "object": "deposit",
      "action": "click",
      "critical": true,
      "attributes": ["channel", "amount_band"]
    },
    "withdraw_click": {
      "object": "withdraw",
      "action": "click",
      "critical": true,
      "attributes": ["channel", "amount_band"]
    },
    "promo_claim": {
      "object": "promo",
      "action": "claim",
      "critical": false,
      "attributes": ["campaign_id", "promo_id"]
    },
    "promo_impression": {
      "object": "promo",
      "action": "impression",
      "critical": false,
      "attributes": ["campaign_id", "promo_id"]
    },
    "kyc_submit": {
      "object": "kyc",
      "action": "submit",
      "critical": false,
      "attributes": ["kyc_step", "outcome"]
    },
    "cms_content_impression": {
      "object": "cms_content",
      "action": "impression",
      "critical": false,
      "attributes": ["content_id", "action"]
    },
    "cms_content_click": {
      "object": "cms_content",
      "action": "click",
      "critical": false,
      "attributes": ["content_id", "action"]
    },
    "cms_content_close": {
      "object": "cms_content",
      "action": "close",
      "critical": false,
      "attributes": ["content_id", "action"]
    }
  }
}`

// telemetry-schema:end

const telemetryMaxBatchSize = 20

type telemetryEventSpec struct {
	Object     string   `json:"object"`
	Action     string   `json:"action"`
	Critical   bool     `json:"critical"`
	Attributes []string `json:"attributes"`
}

type telemetrySchemaSpec struct {
	SchemaVersion int      `json:"schema_version"`
	Required      []string `json:"required"`
	Identity      struct {
		OneOf []string `json:"one_of"`
	} `json:"identity"`
	CommonAttributes []string                      `json:"common_attributes"`
	ServerOnly       []string                      `json:"server_only"`
	FundEvents       []string                      `json:"fund_events"`
	PIIKeys          []string                      `json:"pii_keys"`
	PIIPatterns      []string                      `json:"pii_patterns"`
	Events           map[string]telemetryEventSpec `json:"events"`
}

// TelemetryEvent is one validated client event. ts_server, trace_id, source
// and sampled are always assigned by the server and never accepted from input.
type TelemetryEvent struct {
	EventID       string         `json:"event_id"`
	EventName     string         `json:"event_name"`
	SchemaVersion int            `json:"schema_version"`
	UserID        *string        `json:"user_id,omitempty"`
	AnonID        *string        `json:"anon_id,omitempty"`
	DeviceID      string         `json:"device_id"`
	SessionID     string         `json:"session_id"`
	TsClient      time.Time      `json:"ts_client"`
	Page          string         `json:"page"`
	Module        string         `json:"module"`
	Platform      string         `json:"platform"`
	AppVersion    string         `json:"app_version"`
	Locale        string         `json:"locale"`
	Currency      string         `json:"currency"`
	Attributes    map[string]any `json:"attributes"`
}

// TelemetryIngestResult reports how many events of a batch reached the ODS.
type TelemetryIngestResult struct {
	Received   int       `json:"received"`
	Accepted   int       `json:"accepted"`
	Duplicates int       `json:"duplicates"`
	Dropped    int       `json:"dropped"`
	TSServer   time.Time `json:"ts_server"`
}

// TelemetryConfig configures the ingest endpoint. ReportSchema selects the
// schema holding the frozen W0 report_ods_events and telemetry_schemas tables.
type TelemetryConfig struct {
	ReportSchema string
	SampleRates  map[string]float64
	MaxClockSkew time.Duration
}

// TelemetryStore writes H5/CMS telemetry into the frozen W0 ODS table.
type TelemetryStore struct {
	pool         *pgxpool.Pool
	odsTable     string
	schemasTable string
	spec         telemetrySchemaSpec
	allowedTop   map[string]bool
	serverOnly   map[string]bool
	fundEvents   map[string]bool
	piiKeys      map[string]bool
	piiPatterns  []*regexp.Regexp
	sampleRates  map[string]float64
	maxClockSkew time.Duration
}

type telemetryError struct {
	status  int
	message string
}

func (e *telemetryError) Error() string { return e.message }

func parseTelemetrySchema() telemetrySchemaSpec {
	var spec telemetrySchemaSpec
	if err := json.Unmarshal([]byte(telemetryServerSchema), &spec); err != nil {
		panic(fmt.Sprintf("report: invalid telemetry schema: %v", err))
	}
	return spec
}

var telemetrySpec = parseTelemetrySchema()

// NewTelemetryStore validates configuration and prepares sanitized identifiers.
func NewTelemetryStore(pool *pgxpool.Pool, cfg TelemetryConfig) (*TelemetryStore, error) {
	if pool == nil {
		return nil, fmt.Errorf("report: nil telemetry database pool")
	}
	if !identifierPattern.MatchString(cfg.ReportSchema) || len(cfg.ReportSchema) > 63 {
		return nil, fmt.Errorf("report: invalid telemetry schema identifier %q", cfg.ReportSchema)
	}
	s := &TelemetryStore{
		pool:         pool,
		odsTable:     pgx.Identifier{cfg.ReportSchema, "report_ods_events"}.Sanitize(),
		schemasTable: pgx.Identifier{cfg.ReportSchema, "telemetry_schemas"}.Sanitize(),
		spec:         telemetrySpec,
		allowedTop:   make(map[string]bool),
		serverOnly:   make(map[string]bool),
		fundEvents:   make(map[string]bool),
		piiKeys:      make(map[string]bool),
		sampleRates:  make(map[string]float64),
		maxClockSkew: cfg.MaxClockSkew,
	}
	if s.maxClockSkew <= 0 {
		s.maxClockSkew = 5 * time.Minute
	}
	for _, key := range telemetrySpec.CommonAttributes {
		s.allowedTop[key] = true
	}
	for _, key := range telemetrySpec.ServerOnly {
		s.serverOnly[key] = true
	}
	for _, name := range telemetrySpec.FundEvents {
		s.fundEvents[name] = true
	}
	for _, key := range telemetrySpec.PIIKeys {
		s.piiKeys[key] = true
	}
	for _, pattern := range telemetrySpec.PIIPatterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("report: invalid PII pattern %q: %w", pattern, err)
		}
		s.piiPatterns = append(s.piiPatterns, re)
	}
	for name, rate := range cfg.SampleRates {
		if rate < 0 || rate > 1 {
			return nil, fmt.Errorf("report: invalid sample rate %q=%v", name, rate)
		}
		s.sampleRates[name] = rate
	}
	return s, nil
}

// RegisterTelemetryRoutes exposes the H5 ingest endpoint. Routing, auth
// middleware and server wiring are applied by the main service (see report).
func (s *TelemetryStore) RegisterTelemetryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/telemetry/events", s.handleTelemetryEvents)
}

func (s *TelemetryStore) handleTelemetryEvents(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("user_id") || r.URL.Query().Has("tenant_id") {
		writeReportError(w, http.StatusForbidden, "identity must come from the authenticated context")
		return
	}
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" {
		writeReportError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var payload struct {
		Events []json.RawMessage `json:"events"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&payload); err != nil {
		writeReportError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if len(payload.Events) == 0 {
		writeReportError(w, http.StatusBadRequest, "events must not be empty")
		return
	}
	if len(payload.Events) > telemetryMaxBatchSize {
		writeReportError(w, http.StatusRequestEntityTooLarge, "batch must contain at most 20 events")
		return
	}
	result, err := s.Ingest(r.Context(), identity.TenantID, identity.UserID, api.RequestIDFromContext(r.Context()), payload.Events)
	if err != nil {
		var terr *telemetryError
		if errors.As(err, &terr) {
			writeReportError(w, terr.status, terr.message)
			return
		}
		writeReportError(w, http.StatusInternalServerError, "failed to ingest telemetry")
		return
	}
	writeReportJSON(w, http.StatusOK, result)
}

type preparedTelemetry struct {
	event   TelemetryEvent
	attrs   []byte
	sampled bool
	source  string
}

// Ingest validates a whole batch before writing anything to the ODS. Sampling
// never applies to fund events; those are marked h5_assist because the server
// event remains authoritative.
func (s *TelemetryStore) Ingest(ctx context.Context, tenantID, userID, traceID string, rawEvents []json.RawMessage) (TelemetryIngestResult, error) {
	result := TelemetryIngestResult{Received: len(rawEvents), TSServer: time.Now().UTC()}
	if len(rawEvents) > telemetryMaxBatchSize {
		return result, &telemetryError{http.StatusRequestEntityTooLarge, "batch must contain at most 20 events"}
	}
	prepared := make([]preparedTelemetry, 0, len(rawEvents))
	for _, raw := range rawEvents {
		item, err := s.prepareEvent(tenantID, userID, raw)
		if err != nil {
			return result, err
		}
		if !item.sampled {
			result.Dropped++
			continue
		}
		prepared = append(prepared, item)
	}
	if err := s.insertBatch(ctx, tenantID, traceID, result.TSServer, prepared, &result); err != nil {
		return result, err
	}
	return result, nil
}

func (s *TelemetryStore) prepareEvent(tenantID, userID string, raw json.RawMessage) (preparedTelemetry, error) {
	var empty preparedTelemetry
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return empty, &telemetryError{http.StatusUnprocessableEntity, "event must be a JSON object"}
	}
	for key := range fields {
		if s.serverOnly[key] {
			return empty, &telemetryError{http.StatusBadRequest, "server-owned fields are not accepted"}
		}
		if !s.allowedTop[key] {
			return empty, &telemetryError{http.StatusUnprocessableEntity, "unknown event attribute"}
		}
	}
	for _, pattern := range s.piiPatterns {
		if pattern.Match(raw) {
			return empty, &telemetryError{http.StatusUnprocessableEntity, "PII plaintext is not allowed"}
		}
	}
	eventName := telemetryStringField(fields, "event_name")
	spec, known := s.spec.Events[eventName]
	if !known {
		return empty, &telemetryError{http.StatusUnprocessableEntity, "unknown event name"}
	}
	version, err := telemetryIntField(fields, "schema_version")
	if err != nil || version != s.spec.SchemaVersion {
		return empty, &telemetryError{http.StatusUnprocessableEntity, "unsupported schema_version"}
	}
	tsClientRaw := telemetryStringField(fields, "ts_client")
	tsClient, err := time.Parse(time.RFC3339Nano, tsClientRaw)
	if err != nil {
		return empty, &telemetryError{http.StatusUnprocessableEntity, "ts_client must be RFC3339"}
	}
	if delta := time.Since(tsClient); delta > s.maxClockSkew || -delta > s.maxClockSkew {
		return empty, &telemetryError{http.StatusBadRequest, "ts_client outside accepted window"}
	}
	for _, key := range s.spec.Required {
		if key == "schema_version" || key == "ts_client" {
			continue
		}
		if telemetryStringField(fields, key) == "" {
			return empty, &telemetryError{http.StatusUnprocessableEntity, "missing required field: " + key}
		}
	}
	bodyUserID := telemetryStringField(fields, "user_id")
	if bodyUserID != "" && bodyUserID != userID {
		return empty, &telemetryError{http.StatusForbidden, "user_id must come from the authenticated context"}
	}
	event := TelemetryEvent{
		EventID:       telemetryStringField(fields, "event_id"),
		EventName:     eventName,
		SchemaVersion: version,
		DeviceID:      telemetryStringField(fields, "device_id"),
		SessionID:     telemetryStringField(fields, "session_id"),
		TsClient:      tsClient.UTC(),
		Page:          telemetryStringField(fields, "page"),
		Module:        telemetryStringField(fields, "module"),
		Platform:      telemetryStringField(fields, "platform"),
		AppVersion:    telemetryStringField(fields, "app_version"),
		Locale:        telemetryStringField(fields, "locale"),
		Currency:      telemetryStringField(fields, "currency"),
		Attributes:    map[string]any{},
	}
	if userID != "" {
		event.UserID = &userID
	} else {
		anonID := telemetryStringField(fields, "anon_id")
		if anonID == "" {
			return empty, &telemetryError{http.StatusUnprocessableEntity, "user_id or anon_id is required"}
		}
		event.AnonID = &anonID
	}
	if rawAttrs, ok := fields["attributes"]; ok {
		var attrs map[string]any
		if err := json.Unmarshal(rawAttrs, &attrs); err != nil {
			return empty, &telemetryError{http.StatusUnprocessableEntity, "attributes must be an object"}
		}
		for key, value := range attrs {
			if s.serverOnly[key] {
				return empty, &telemetryError{http.StatusBadRequest, "server-owned fields are not accepted"}
			}
			if s.piiKeys[key] {
				return empty, &telemetryError{http.StatusUnprocessableEntity, "PII attribute key is not allowed"}
			}
			if !containsString(spec.Attributes, key) {
				return empty, &telemetryError{http.StatusUnprocessableEntity, "unknown event attribute"}
			}
			switch value.(type) {
			case nil, string, bool, float64, json.Number:
			default:
				return empty, &telemetryError{http.StatusUnprocessableEntity, "nested attribute values are not allowed"}
			}
			event.Attributes[key] = value
		}
	}
	attrsJSON, err := json.Marshal(event.Attributes)
	if err != nil {
		return empty, &telemetryError{http.StatusUnprocessableEntity, "invalid attributes"}
	}
	sampled := true
	if !s.fundEvents[eventName] {
		rate, configured := s.sampleRates[eventName]
		if !configured {
			rate = 1
		}
		if rate < 1 {
			sampled = telemetrySample(rate)
		}
	}
	source := "h5"
	if s.fundEvents[eventName] {
		source = "h5_assist"
	}
	return preparedTelemetry{event: event, attrs: attrsJSON, sampled: sampled, source: source}, nil
}

func (s *TelemetryStore) insertBatch(ctx context.Context, tenantID, traceID string, tsServer time.Time, items []preparedTelemetry, result *TelemetryIngestResult) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	query := fmt.Sprintf(`INSERT INTO %s
		(event_id, tenant_id, event_name, schema_version, user_id, anon_id, device_id, session_id,
		 ts_client, ts_server, page, module, platform, app_version, locale, currency, trace_id,
		 sampled, attributes, source)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT (tenant_id, event_id) DO NOTHING`, s.odsTable)
	for _, item := range items {
		ev := item.event
		tag, err := tx.Exec(ctx, query,
			ev.EventID, tenantID, ev.EventName, ev.SchemaVersion, ev.UserID, ev.AnonID,
			ev.DeviceID, ev.SessionID, ev.TsClient, tsServer, ev.Page, ev.Module, ev.Platform,
			ev.AppVersion, ev.Locale, ev.Currency, traceID, item.sampled, string(item.attrs), item.source)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			result.Duplicates++
		} else {
			result.Accepted++
		}
	}
	return tx.Commit(ctx)
}

// EmitCMS implements cms.ODSSink with the shared schema and ODS table. CMS
// telemetry carries its own source label and shares event definitions (e.g.
// cms_content_impression) with H5 schema validation.
func (s *TelemetryStore) EmitCMS(ctx context.Context, tenantID, eventName, userID, deviceID, page, module string, attrs map[string]any) error {
	spec, known := s.spec.Events[eventName]
	if !known || tenantID == "" {
		return &telemetryError{http.StatusUnprocessableEntity, "unknown CMS telemetry event"}
	}
	if attrs == nil {
		attrs = map[string]any{}
	}
	for key, value := range attrs {
		if s.piiKeys[key] || !containsString(spec.Attributes, key) {
			return &telemetryError{http.StatusUnprocessableEntity, "invalid CMS telemetry attribute"}
		}
		switch value.(type) {
		case nil, string, bool, float64, int, int64:
		default:
			return &telemetryError{http.StatusUnprocessableEntity, "invalid CMS telemetry attribute value"}
		}
	}
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		return err
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return err
	}
	now := time.Now().UTC()
	event := TelemetryEvent{
		EventID:       "cms-" + hex.EncodeToString(idBytes),
		EventName:     eventName,
		SchemaVersion: s.spec.SchemaVersion,
		DeviceID:      deviceID,
		SessionID:     "cms-server",
		TsClient:      now,
		Page:          page,
		Module:        module,
		Platform:      "server",
		AppVersion:    "cms",
		Locale:        "zh-CN",
		Currency:      "CNY",
		Attributes:    attrs,
	}
	if userID != "" {
		event.UserID = &userID
	} else {
		anon := "cms-anon"
		event.AnonID = &anon
	}
	_, err = s.pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s
		(event_id, tenant_id, event_name, schema_version, user_id, anon_id, device_id, session_id,
		 ts_client, ts_server, page, module, platform, app_version, locale, currency, trace_id,
		 sampled, attributes, source)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT (tenant_id, event_id) DO NOTHING`, s.odsTable),
		event.EventID, tenantID, event.EventName, event.SchemaVersion, event.UserID, event.AnonID,
		event.DeviceID, event.SessionID, event.TsClient, now, event.Page, event.Module, event.Platform,
		event.AppVersion, event.Locale, event.Currency, "", true, string(attrsJSON), "cms")
	return err
}

func telemetryStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func telemetryIntField(fields map[string]json.RawMessage, key string) (int, error) {
	raw, ok := fields[key]
	if !ok {
		return 0, fmt.Errorf("missing %s", key)
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, err
	}
	return value, nil
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func telemetrySample(rate float64) bool {
	max := big.NewInt(1_000_000)
	draw, err := rand.Int(rand.Reader, max)
	if err != nil {
		return true // fail-open: never drop data because entropy failed
	}
	return draw.Int64() < int64(rate*1_000_000)
}
