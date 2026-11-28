package gateway

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/api"
)

func wireMoney(amountMinor int64, currency string) map[string]any {
	return map[string]any{"amount_minor": amountMinor, "currency": currency}
}

func parseStatusQuery(w http.ResponseWriter, r *http.Request, labels map[int16]string, max int16) (int16, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("status"))
	if raw == "" {
		return 0, true
	}
	if value, err := strconv.ParseInt(raw, 10, 16); err == nil {
		if value >= 1 && value <= int64(max) {
			return int16(value), true
		}
	} else {
		for value, label := range labels {
			if strings.EqualFold(raw, label) {
				return value, true
			}
		}
	}
	api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "invalid status")
	return 0, false
}

func parseCreatedFrom(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	raw := r.URL.Query().Get("created_from")
	if raw == "" {
		return time.Time{}, true
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "created_from must be RFC3339")
		return time.Time{}, false
	}
	return value.UTC(), true
}
