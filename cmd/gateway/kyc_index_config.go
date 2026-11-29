package main

import (
	"fmt"
	"strings"

	"bcgame/internal/auth"
)

func gatewayKYCIndexKey(getenv func(string) string) ([]byte, error) {
	key, err := auth.ParseKYCIndexKey(getenv("KYC_INDEX_KEY"))
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	if strings.EqualFold(strings.TrimSpace(getenv("APP_ENV")), "production") && len(key) == 0 {
		return nil, fmt.Errorf("gateway: production requires KYC_INDEX_KEY as 32 bytes of standard base64 or 64 hex characters")
	}
	return key, nil
}
