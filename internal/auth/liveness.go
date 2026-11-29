package auth

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"
)

// LivenessRequest contains only the owner-scoped selfie needed by a provider.
// Implementations must not persist or log the image bytes.
type LivenessRequest struct {
	TenantID     string
	UserID       string
	SelfieFileID string
	Selfie       []byte
}

// LivenessResult is a provider verdict. A nil score means no automated score
// was produced; NeedsManual explicitly routes the record to human review.
type LivenessResult struct {
	Provider       string
	NeedsManual    bool
	LivenessScore  *float64
	FaceMatchScore *float64
}

// LivenessChecker is the boundary for a configured liveness/face provider.
type LivenessChecker interface {
	Check(ctx context.Context, request LivenessRequest) (LivenessResult, error)
}

// ManualLivenessChecker never invents a score or claims an automated pass.
type ManualLivenessChecker struct{}

func (ManualLivenessChecker) Check(ctx context.Context, _ LivenessRequest) (LivenessResult, error) {
	if err := ctx.Err(); err != nil {
		return LivenessResult{}, err
	}
	return LivenessResult{Provider: "manual", NeedsManual: true}, nil
}

// WithLivenessChecker returns a store copy with an injected provider. Passing
// nil disables provider invocation and leaves liveness metadata unset.
func (s *Store) WithLivenessChecker(checker LivenessChecker) *Store {
	configured := *s
	configured.livenessChecker = checker
	return &configured
}

func (s *Store) checkLiveness(ctx context.Context, tenantID, userID, selfieFileID string) (LivenessResult, error) {
	if s.livenessChecker == nil {
		return LivenessResult{}, nil
	}
	if selfieFileID == "" {
		return LivenessResult{}, ErrInvalidKYCDocument
	}
	reader, _, err := s.openKYCDocument(ctx, tenantID, userID, selfieFileID, "selfie")
	if err != nil {
		return LivenessResult{}, err
	}
	defer reader.Close()
	selfie, err := io.ReadAll(io.LimitReader(reader, maxKYCDocumentBytes+1))
	if err != nil {
		return LivenessResult{}, fmt.Errorf("auth: read kyc selfie for liveness: %w", err)
	}
	if len(selfie) == 0 || len(selfie) > maxKYCDocumentBytes {
		return LivenessResult{}, ErrInvalidKYCDocument
	}
	result, err := s.livenessChecker.Check(ctx, LivenessRequest{
		TenantID: tenantID, UserID: userID, SelfieFileID: selfieFileID, Selfie: selfie,
	})
	if err != nil {
		return LivenessResult{}, fmt.Errorf("auth: liveness provider: %w", err)
	}
	result.Provider = strings.TrimSpace(result.Provider)
	if result.Provider == "" || !validLivenessScore(result.LivenessScore) || !validLivenessScore(result.FaceMatchScore) {
		return LivenessResult{}, ErrInvalidLivenessResult
	}
	return result, nil
}

func validLivenessScore(score *float64) bool {
	if score == nil {
		return true
	}
	return !math.IsNaN(*score) && !math.IsInf(*score, 0) && *score >= 0 && *score <= 100
}
