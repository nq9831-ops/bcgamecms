package auth

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"testing"

	"bcgame/internal/auth/kyctest"
)

type livenessCheckerFunc func(context.Context, LivenessRequest) (LivenessResult, error)

func (f livenessCheckerFunc) Check(ctx context.Context, request LivenessRequest) (LivenessResult, error) {
	return f(ctx, request)
}

func float64Pointer(value float64) *float64 { return &value }

func TestManualLivenessCheckerRequestsReviewWithoutInventingScores(t *testing.T) {
	checker := ManualLivenessChecker{}
	result, err := checker.Check(context.Background(), LivenessRequest{
		TenantID: "t1", UserID: "user", SelfieFileID: "selfie", Selfie: []byte("image"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.NeedsManual || result.Provider != "manual" || result.LivenessScore != nil || result.FaceMatchScore != nil {
		t.Fatalf("manual result = %+v, want needs_manual with no scores", result)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checker.Check(ctx, LivenessRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Check error = %v", err)
	}
}

func TestSubmitKYCWithFilesPersistsManualLivenessResult(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.JPEG(t)), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithLivenessChecker(ManualLivenessChecker{})
	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID)
	if err != nil {
		t.Fatal(err)
	}
	var needsManual bool
	var provider string
	var livenessScore, faceMatchScore *float64
	if err := store.pool.QueryRow(ctx, `SELECT liveness_needs_manual, liveness_provider, liveness_score, face_match_score
		FROM kyc_records WHERE id = $1`, recordID).Scan(&needsManual, &provider, &livenessScore, &faceMatchScore); err != nil {
		t.Fatal(err)
	}
	if !needsManual || provider != "manual" || livenessScore != nil || faceMatchScore != nil {
		t.Fatalf("stored liveness = %v, %q, %v, %v", needsManual, provider, livenessScore, faceMatchScore)
	}
	detail, err := store.GetKYCRecord(ctx, "t1", userID)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.LivenessNeedsManual || detail.LivenessProvider == nil || *detail.LivenessProvider != "manual" {
		t.Fatalf("detail liveness = %+v", detail)
	}
}

func TestSubmitKYCWithFilesPassesOwnedSelfieToProviderAndPersistsScores(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfie := kyctest.PNG(t)
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(selfie), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	var received LivenessRequest
	store = store.WithLivenessChecker(livenessCheckerFunc(func(_ context.Context, request LivenessRequest) (LivenessResult, error) {
		received = request
		return LivenessResult{
			Provider: "test-provider", LivenessScore: float64Pointer(91.25), FaceMatchScore: float64Pointer(88.5),
		}, nil
	}))
	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID)
	if err != nil {
		t.Fatal(err)
	}
	if received.TenantID != "t1" || received.UserID != userID || received.SelfieFileID != selfieID || !bytes.Equal(received.Selfie, selfie) {
		t.Fatalf("provider request = %+v", received)
	}
	var needsManual bool
	var provider string
	var livenessScore, faceMatchScore float64
	if err := store.pool.QueryRow(ctx, `SELECT liveness_needs_manual, liveness_provider, liveness_score, face_match_score
		FROM kyc_records WHERE id = $1`, recordID).Scan(&needsManual, &provider, &livenessScore, &faceMatchScore); err != nil {
		t.Fatal(err)
	}
	if needsManual || provider != "test-provider" || livenessScore != 91.25 || faceMatchScore != 88.5 {
		t.Fatalf("stored liveness = %v, %q, %v, %v", needsManual, provider, livenessScore, faceMatchScore)
	}
}

func TestGetKYCRecordIncludesLivenessWithoutChecker(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithLivenessChecker(ManualLivenessChecker{})
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID); err != nil {
		t.Fatal(err)
	}
	detail, err := store.WithLivenessChecker(nil).GetKYCRecord(ctx, "t1", userID)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.LivenessNeedsManual || detail.LivenessProvider == nil || *detail.LivenessProvider != "manual" {
		t.Fatalf("reader without checker lost persisted liveness: %+v", detail)
	}
}

func TestSubmitKYCWithFilesRejectsInvalidLivenessResultsWithoutRecord(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		result LivenessResult
	}{
		{"missing provider", LivenessResult{NeedsManual: true}},
		{"negative score", LivenessResult{Provider: "provider", LivenessScore: float64Pointer(-0.01)}},
		{"score above 100", LivenessResult{Provider: "provider", FaceMatchScore: float64Pointer(100.01)}},
		{"nan score", LivenessResult{Provider: "provider", LivenessScore: float64Pointer(math.NaN())}},
		{"infinite score", LivenessResult{Provider: "provider", FaceMatchScore: float64Pointer(math.Inf(1))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configured := store.WithLivenessChecker(livenessCheckerFunc(func(context.Context, LivenessRequest) (LivenessResult, error) {
				return tc.result, nil
			}))
			if _, err := configured.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID); !errors.Is(err, ErrInvalidLivenessResult) {
				t.Fatalf("SubmitKYCWithFiles error = %v, want ErrInvalidLivenessResult", err)
			}
		})
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_records`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid provider results created %d records", count)
	}
}

func TestSubmitKYCWithFilesPropagatesLivenessProviderFailure(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("provider unavailable")
	store = store.WithLivenessChecker(livenessCheckerFunc(func(context.Context, LivenessRequest) (LivenessResult, error) {
		return LivenessResult{}, failure
	}))
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID); !errors.Is(err, failure) {
		t.Fatalf("provider failure = %v", err)
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_records`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("provider failure created %d records", count)
	}
}

func TestSubmitKYCWithFilesLivenessRequiresOwnedActiveSelfie(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	otherID := registerUser(t, s, "t1", "bobby")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	store = store.WithLivenessChecker(livenessCheckerFunc(func(context.Context, LivenessRequest) (LivenessResult, error) {
		calls++
		return LivenessResult{Provider: "manual", NeedsManual: true}, nil
	}))
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", ""); !errors.Is(err, ErrInvalidKYCDocument) {
		t.Fatalf("missing selfie error = %v", err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", otherID, 1, "ID_CARD", "110101199001011235", "Bobby", "", "", selfieID); !errors.Is(err, ErrKYCDocumentNotFound) {
		t.Fatalf("foreign selfie error = %v", err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET status = 0 WHERE id = $1`, selfieID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID); !errors.Is(err, ErrKYCDocumentNotFound) {
		t.Fatalf("inactive selfie error = %v", err)
	}
	if calls != 0 {
		t.Fatalf("provider called %d times for missing, foreign, or inactive selfie", calls)
	}
}

func setupAuthPreLiveness005(t *testing.T) (*Service, *Store) {
	t.Helper()
	s, store := setupAuthWithFiles(t)
	if _, err := store.pool.Exec(context.Background(), `
		ALTER TABLE kyc_records
		DROP COLUMN liveness_needs_manual, DROP COLUMN liveness_provider`); err != nil {
		t.Fatal(err)
	}
	// Scores existed in 002 and must remain available.
	var scoreColumns int
	if err := store.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'kyc_records'
		AND column_name IN ('liveness_score', 'face_match_score')`).Scan(&scoreColumns); err != nil {
		t.Fatal(err)
	}
	if scoreColumns != 2 {
		t.Fatalf("002 score columns = %d, want 2", scoreColumns)
	}
	return s, store
}

func TestSubmitKYCWithFilesWithoutCheckerSupportsPre005Schema(t *testing.T) {
	s, store := setupAuthPreLiveness005(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	frontID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", frontID, "", "")
	if err != nil {
		t.Fatalf("legacy submit: %v", err)
	}
	var status int16
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kyc_records WHERE id = $1`, recordID).Scan(&status); err != nil || status != 1 {
		t.Fatalf("legacy record status = %d, %v", status, err)
	}
}

func TestGetKYCRecordWithoutCheckerSupportsPre005Schema(t *testing.T) {
	s, store := setupAuthPreLiveness005(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status)
		VALUES ('legacy', 't1', $1, 1, 'ID_CARD', 'doc', 'doc', 'name', 1)`, userID); err != nil {
		t.Fatal(err)
	}
	detail, err := store.GetKYCRecord(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("legacy get: %v", err)
	}
	if detail.ID != "legacy" || detail.LivenessNeedsManual || detail.LivenessProvider != nil {
		t.Fatalf("legacy detail = %+v", detail)
	}
}

func TestSubmitKYCWithFilesRejectsIDDocumentsAsSelfieBeforeProvider(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	calls := 0
	store = store.WithLivenessChecker(livenessCheckerFunc(func(context.Context, LivenessRequest) (LivenessResult, error) {
		calls++
		return LivenessResult{Provider: "manual", NeedsManual: true}, nil
	}))
	for _, kind := range []string{"front", "back"} {
		fileID, err := store.SaveKYCDocument(ctx, "t1", userID, kind, bytes.NewReader(kyctest.PNG(t)), "image/png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", fileID); !errors.Is(err, ErrKYCDocumentNotFound) {
			t.Fatalf("%s as selfie error = %v, want ErrKYCDocumentNotFound", kind, err)
		}
	}
	if calls != 0 {
		t.Fatalf("provider called %d times for front/back selfies", calls)
	}
}

func TestSubmitKYCWithFilesRevalidatesSelfieKindInTransaction(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithLivenessChecker(livenessCheckerFunc(func(context.Context, LivenessRequest) (LivenessResult, error) {
		if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET kind = 'front' WHERE id = $1`, selfieID); err != nil {
			t.Fatal(err)
		}
		return LivenessResult{Provider: "manual", NeedsManual: true}, nil
	}))
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", selfieID); !errors.Is(err, ErrKYCDocumentNotFound) {
		t.Fatalf("kind changed during provider call error = %v, want ErrKYCDocumentNotFound", err)
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_records`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("records = %d, %v; want 0, nil", count, err)
	}
}

func TestKYCLivenessMigrationReplay(t *testing.T) {
	s := setupAuth(t)
	migration, err := os.ReadFile("../../db/auth/migrations/005_kyc_liveness.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.store.pool.Exec(context.Background(), string(migration)); err != nil {
			t.Fatalf("replay migration %d: %v", i+1, err)
		}
	}
	userID := registerUser(t, s, "t1", "alice")
	if _, err := s.store.pool.Exec(context.Background(), `
		INSERT INTO kyc_records
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status)
		VALUES ('migration-row', 't1', $1, 1, 'ID_CARD', 'hash', 'hash', 'hash', 1)`, userID); err != nil {
		t.Fatal(err)
	}
	var needsManual bool
	var provider *string
	if err := s.store.pool.QueryRow(context.Background(), `SELECT liveness_needs_manual, liveness_provider FROM kyc_records WHERE id = 'migration-row'`).
		Scan(&needsManual, &provider); err != nil {
		t.Fatal(err)
	}
	if needsManual || provider != nil {
		t.Fatalf("migration defaults = %v, %v; want false, nil", needsManual, provider)
	}
}
