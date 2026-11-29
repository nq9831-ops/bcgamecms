package main

import (
	"fmt"
	"strings"

	"bcgame/internal/auth"
)

func parseAuthKYCIndexKey(raw string, production bool) ([]byte, error) {
	key, err := auth.ParseKYCIndexKey(raw)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	if production && len(key) == 0 {
		return nil, fmt.Errorf("auth: production requires KYC_INDEX_KEY as 32 bytes of standard base64 or 64 hex characters")
	}
	return key, nil
}

func authProductionEnvironment(getenv func(string) string) bool {
	return strings.EqualFold(strings.TrimSpace(getenv("APP_ENV")), "production")
}
