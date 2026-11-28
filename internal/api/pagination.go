package api

import (
	"net/http"
	"strconv"
)

// Cursor pagination contract from 09 §1: limit defaults to 100, is capped at
// 500 and deep offset paging is not offered.
const (
	DefaultPageLimit = 100
	MaxPageLimit     = 500
	maxCursorLength  = 128
)

// Page is the parsed cursor pagination request.
type Page struct {
	Limit  int
	Cursor string
}

// ParsePage reads cursor/limit and wraps validation failures in a 400
// APIError so handlers can pass the error straight to WriteAPIError.
func ParsePage(r *http.Request) (Page, error) {
	q := r.URL.Query()
	page := Page{Limit: DefaultPageLimit}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxPageLimit {
			return Page{}, Errorf(http.StatusBadRequest, CodeValidationFailed,
				"limit must be an integer between 1 and 500")
		}
		page.Limit = limit
	}
	cursor := q.Get("cursor")
	if len(cursor) > maxCursorLength {
		return Page{}, Errorf(http.StatusBadRequest, CodeValidationFailed, "cursor is too long")
	}
	page.Cursor = cursor
	return page, nil
}
