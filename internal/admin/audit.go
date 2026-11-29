package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Audit appends one audit row for every request, including authentication failures.
func Audit(store *Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := maxAuditResponseBytes
		if isKYCFileDownload(r) {
			limit = maxKYCDownloadResponseBytes
		}
		buffer := newResponseBuffer(limit)
		rec := &statusRecorder{ResponseWriter: buffer, status: http.StatusOK}
		bodyCapture := &auditBodyCapture{ReadCloser: r.Body}
		r.Body = bodyCapture
		next.ServeHTTP(rec, r)

		actor := "anonymous"
		if value := r.Context().Value(actorContextKey{}); value != nil {
			if configured, ok := value.(string); ok {
				actor = configured
			}
		}
		statusCode := rec.status
		if buffer.overflow {
			statusCode = http.StatusInternalServerError
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		params := summarizeRequestParams(r.URL.Query(), bodyCapture)
		if event, ok := r.Context().Value(auditEventContextKey{}).(auditEvent); ok {
			params = mergeAuditEvent(params, event)
		}
		if hit, ok := r.Context().Value(kycCrossTenantHitContextKey{}).(bool); ok {
			var summary map[string]json.RawMessage
			if json.Unmarshal([]byte(params), &summary) == nil {
				if len(summary) >= maxSummaryKeys {
					keys := make([]string, 0, len(summary))
					for key := range summary {
						keys = append(keys, key)
					}
					sort.Strings(keys)
					for _, key := range keys {
						if key != "truncated" && key != "body.cross_tenant_hit" {
							delete(summary, key)
							break
						}
					}
				}
				summary["body.cross_tenant_hit"], _ = json.Marshal([]string{strconv.FormatBool(hit)})
				if encoded, err := json.Marshal(summary); err == nil {
					params = string(encoded)
				}
			}
		}
		if err := store.writeAudit(ctx, auditEntry{
			Actor:      actor,
			Method:     r.Method,
			Path:       r.URL.Path,
			Params:     params,
			StatusCode: statusCode,
			IP:         remoteIP(r),
			UserAgent:  r.UserAgent(),
			CreatedAt:  time.Now().UTC(),
		}); err != nil {
			slog.Error("write admin audit log", "error", err, "method", r.Method, "path", r.URL.Path)
			http.Error(w, "audit failed", http.StatusInternalServerError)
			return
		}
		if buffer.overflow {
			http.Error(w, "response too large", http.StatusInternalServerError)
			return
		}
		buffer.flush(w)
	})
}

const (
	maxAuditResponseBytes       = 4 << 20
	maxKYCDownloadResponseBytes = 6 << 20
	maxAuditBodyBytes           = 64 << 10
	maxSummaryKeys              = 50
	maxSummaryKeyBytes          = 256
	maxSummaryValues            = 10
	maxSummaryValueBytes        = 512
)

var errAuditResponseTooLarge = errors.New("audit response too large")

func isKYCFileDownload(r *http.Request) bool {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	return len(parts) == 6 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "kyc" && parts[4] == "files"
}

type auditEvent struct {
	Action     string
	ResourceID string
	Kind       string
	Bytes      int64
}

type auditEventContextKey struct{}

func setAuditEvent(r *http.Request, event auditEvent) {
	*r = *r.WithContext(context.WithValue(r.Context(), auditEventContextKey{}, event))
}

func mergeAuditEvent(params string, event auditEvent) string {
	var summary map[string]json.RawMessage
	if json.Unmarshal([]byte(params), &summary) != nil || summary == nil {
		summary = make(map[string]json.RawMessage)
	}
	fields := map[string]any{
		"event": event.Action, "resource_id": event.ResourceID,
		"kind": event.Kind, "bytes": event.Bytes,
	}
	for key, value := range fields {
		if encoded, err := json.Marshal(value); err == nil {
			summary[key] = encoded
		}
	}
	for len(summary) >= maxSummaryKeys {
		keys := make([]string, 0, len(summary))
		for key := range summary {
			switch key {
			case "event", "resource_id", "kind", "bytes", "truncated", "body.cross_tenant_hit":
				continue
			}
			keys = append(keys, key)
		}
		if len(keys) == 0 {
			break
		}
		sort.Strings(keys)
		delete(summary, keys[0])
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return params
	}
	return string(encoded)
}

type auditBodyCapture struct {
	io.ReadCloser
	buffer    bytes.Buffer
	truncated bool
}

func (c *auditBodyCapture) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	remaining := maxAuditBodyBytes - c.buffer.Len()
	if n > remaining {
		c.buffer.Write(p[:remaining])
		c.truncated = true
	} else {
		c.buffer.Write(p[:n])
	}
	return n, err
}

func summarizeRequestParams(query map[string][]string, capture *auditBodyCapture) string {
	params := make(map[string][]string, len(query))
	for key, values := range query {
		if !auditQueryField(key) {
			continue
		}
		safeValues := make([]string, 0, len(values))
		for _, value := range values {
			if safe, ok := auditScalarValue(key, value); ok {
				safeValues = append(safeValues, safe)
			}
		}
		if len(safeValues) > 0 {
			params[key] = safeValues
		}
	}
	if !capture.truncated && capture.buffer.Len() > 0 {
		var body map[string]json.RawMessage
		if json.Unmarshal(capture.buffer.Bytes(), &body) == nil {
			for _, key := range []string{"tenant_id", "user_id", "type", "status", "sender_type", "sender_id", "is_internal"} {
				raw, ok := body[key]
				if !ok {
					continue
				}
				var value any
				if json.Unmarshal(raw, &value) != nil {
					continue
				}
				var text string
				switch typed := value.(type) {
				case string:
					text = typed
				case float64:
					text = strconv.FormatFloat(typed, 'f', -1, 64)
				case bool:
					text = strconv.FormatBool(typed)
				default:
					continue
				}
				if safe, ok := auditScalarValue(key, text); ok {
					params["body."+key] = []string{safe}
				}
			}
		}
	}
	return summarizeParams(params)
}

func auditQueryField(key string) bool {
	switch key {
	case "tenant_id", "status", "limit", "cursor", "date", "currency", "message_limit", "message_cursor":
		return true
	default:
		return false
	}
}

func auditScalarValue(key, value string) (string, bool) {
	switch key {
	case "tenant_id", "user_id", "sender_id":
		return value, auditID(value)
	case "type":
		switch value {
		case "deposit", "withdrawal", "bet", "account", "kyc", "promo", "complaint", "other":
			return value, true
		}
	case "status":
		parsed, err := strconv.Atoi(value)
		if err == nil && parsed >= 1 && parsed <= 9 {
			return strconv.Itoa(parsed), true
		}
	case "sender_type":
		parsed, err := strconv.Atoi(value)
		if err == nil && parsed >= 1 && parsed <= 4 {
			return strconv.Itoa(parsed), true
		}
	case "is_internal":
		if value == "true" || value == "false" {
			return value, true
		}
	case "limit", "message_limit":
		parsed, err := strconv.Atoi(value)
		if err == nil && parsed >= 1 && parsed <= 200 {
			return strconv.Itoa(parsed), true
		}
	case "date":
		parsed, err := time.Parse(time.DateOnly, value)
		if err == nil {
			return parsed.Format(time.DateOnly), true
		}
	case "currency":
		if len(value) == 3 && value[0] >= 'A' && value[0] <= 'Z' && value[1] >= 'A' && value[1] <= 'Z' && value[2] >= 'A' && value[2] <= 'Z' {
			return value, true
		}
	case "cursor", "message_cursor":
		if value != "" {
			return "[redacted]", true
		}
	}
	return "", false
}

func auditID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' || ch == ':' {
			continue
		}
		return false
	}
	return true
}

func summarizeParams(query map[string][]string) string {
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	summary := make(map[string]any, len(keys)+1)
	truncated := false
	for i, key := range keys {
		if i >= maxSummaryKeys {
			truncated = true
			break
		}
		summaryKey, keyTruncated := summaryText(key, maxSummaryKeyBytes)
		truncated = truncated || keyTruncated
		values := query[key]
		if len(values) > maxSummaryValues {
			values = values[:maxSummaryValues]
			truncated = true
		}
		boundedValues := make([]string, 0, len(values))
		for _, value := range values {
			boundedValue, valueTruncated := summaryText(value, maxSummaryValueBytes)
			truncated = truncated || valueTruncated
			boundedValues = append(boundedValues, boundedValue)
		}
		summary[summaryKey] = boundedValues
	}
	if truncated {
		summary["truncated"] = true
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func summaryText(value string, maxBytes int) (string, bool) {
	value = strings.ToValidUTF8(value, "\uFFFD")
	value = strings.ReplaceAll(value, "\x00", "\uFFFD")
	if len(value) <= maxBytes {
		return value, false
	}
	value = value[:maxBytes]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value, true
}

type responseBuffer struct {
	header      http.Header
	status      int
	wroteHeader bool
	body        bytes.Buffer
	limit       int
	overflow    bool
}

func newResponseBuffer(limit int) *responseBuffer {
	return &responseBuffer{header: make(http.Header), status: http.StatusOK, limit: limit}
}

func (b *responseBuffer) Header() http.Header {
	return b.header
}

func (b *responseBuffer) WriteHeader(code int) {
	if b.wroteHeader || (code >= 100 && code < 200 && code != http.StatusSwitchingProtocols) {
		return
	}
	b.status = code
	b.wroteHeader = true
	b.header = b.header.Clone()
}

func (b *responseBuffer) Write(data []byte) (int, error) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	if b.overflow || len(data) > b.limit-b.body.Len() {
		b.overflow = true
		return 0, errAuditResponseTooLarge
	}
	return b.body.Write(data)
}

func (b *responseBuffer) flush(w http.ResponseWriter) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	for key := range w.Header() {
		delete(w.Header(), key)
	}
	for key, values := range b.header {
		w.Header()[key] = append([]string(nil), values...)
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}

type auditEntry struct {
	Actor      string
	Method     string
	Path       string
	Params     string
	StatusCode int
	IP         string
	UserAgent  string
	CreatedAt  time.Time
}

func (s *Store) writeAudit(ctx context.Context, entry auditEntry) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO `+s.auditSchema+`.admin_audit_logs
			(actor, method, path, params_summary, status_code, ip, user_agent, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		entry.Actor, entry.Method, entry.Path, entry.Params, entry.StatusCode, entry.IP, entry.UserAgent, entry.CreatedAt)
	return err
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(code)
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	if !r.wroteHeader {
		r.status = http.StatusOK
		r.wroteHeader = true
	}
	return r.ResponseWriter.Write(data)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}
