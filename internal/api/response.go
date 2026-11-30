// Package api provides the HTTP transport contract shared by every /v1
// service: the 09 response envelopes, request ids, structured request
// logging, panic recovery, pagination and in-memory rate limiting.
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// Stable error codes. Clients map behaviour from these codes; messages are
// display-only (09 §1.2).
const (
	CodeBadRequest       = "BAD_REQUEST"
	CodeValidationFailed = "VALIDATION_FAILED"
	CodeUnauthenticated  = "UNAUTHENTICATED"
	CodeForbidden        = "FORBIDDEN"
	CodeNotFound         = "NOT_FOUND"
	CodeMethodNotAllowed = "METHOD_NOT_ALLOWED"
	CodeConflict         = "CONFLICT"
	CodeRateLimited      = "RATE_LIMITED"
	CodeInternal         = "INTERNAL"
	CodeUnavailable      = "UNAVAILABLE"
)

const serverTimeFormat = "2006-01-02T15:04:05.000Z07:00"

// APIError is a transport-level error carrying the HTTP status and the stable
// error code returned to clients.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

// Errorf builds an APIError without importing fmt at every call site.
func Errorf(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

type errorEnvelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

type responseMeta struct {
	RequestID  string `json:"request_id"`
	ServerTime string `json:"server_time,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
	HasMore    *bool  `json:"has_more,omitempty"`
}

type successEnvelope struct {
	Data any          `json:"data"`
	Meta responseMeta `json:"meta"`
}

// WriteData writes the 09 success envelope: {"data":..., "meta":{...}}.
func WriteData(w http.ResponseWriter, r *http.Request, status int, data any) {
	writeJSON(w, status, successEnvelope{
		Data: data,
		Meta: responseMeta{RequestID: requestIDFor(r), ServerTime: time.Now().UTC().Format(serverTimeFormat)},
	})
}

// WritePage writes a cursor-paginated list envelope.
func WritePage(w http.ResponseWriter, r *http.Request, data any, nextCursor string, hasMore bool) {
	writeJSON(w, http.StatusOK, successEnvelope{
		Data: data,
		Meta: responseMeta{
			RequestID:  requestIDFor(r),
			ServerTime: time.Now().UTC().Format(serverTimeFormat),
			NextCursor: nextCursor,
			HasMore:    &hasMore,
		},
	})
}

// WriteError writes the fixed error envelope {"code","message","request_id"}.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Code: code, Message: message, RequestID: requestIDFor(r)})
}

// WriteAPIError writes an APIError as its envelope. Errors that are not
// APIErrors are hidden behind a generic 500 so internal details never leak.
func WriteAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		WriteError(w, r, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	WriteError(w, r, http.StatusInternalServerError, CodeInternal, "internal error")
}

// requestIDFor returns the id from the request context, generating one when
// the writer is used outside the middleware chain (e.g. unit tests).
func requestIDFor(r *http.Request) string {
	if id := RequestIDFromContext(r.Context()); id != "" {
		return id
	}
	return newRequestID()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	_ = WriteJSON(w, status, v)
}

// WriteJSON writes v as JSON with the shared content type. It exists for
// services that predate the /v1 envelopes and only need the encoding step.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}
