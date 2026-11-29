package draw

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

const (
	defaultVaultWatermarkTTL = 60 * time.Second
	defaultVaultMaxAttempts  = 5
	defaultVaultLockout      = 15 * time.Minute
	maxVaultMemoryKiB        = 256 * 1024
	maxVaultTime             = 10
	maxVaultThreads          = 16
)

var (
	ErrVaultPassword      = errors.New("draw: invalid vault password")
	ErrVaultLocked        = errors.New("draw: vault temporarily locked")
	ErrVaultNotConfigured = errors.New("draw: vault password is not configured")
)

type VaultConfig struct {
	// PasswordHash accepts either an Argon2id PHC string or a plaintext secret.
	// Plaintext is hashed with Argon2id once at construction; deployments should
	// prefer the PHC form so the environment contains a verifier, not a password.
	PasswordHash string
	MaxAttempts  int
	Lockout      time.Duration
	// WatermarkTTL is retained for configuration compatibility. Vault previews
	// always use the mandatory 60-second watermark lifetime.
	WatermarkTTL time.Duration
}

type VaultRequest struct {
	Actor    string
	TenantID string
	DrawID   string
	IP       string
	Reason   string
	Password string
}

type Watermark struct {
	Text       string    `json:"text"`
	IssuedAt   time.Time `json:"issued_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	TTLSeconds int       `json:"ttl_seconds"`
}

type VaultPreview struct {
	RevealedDraw
	Watermark Watermark `json:"watermark"`
}

type Vault struct {
	store        *Store
	passwordHash string
	maxAttempts  int
	lockout      time.Duration
	watermarkTTL time.Duration
	now          func() time.Time
}

func NewVault(store *Store, cfg VaultConfig) (*Vault, error) {
	if store == nil {
		return nil, errors.New("draw: nil store")
	}
	passwordHash := strings.TrimSpace(cfg.PasswordHash)
	if passwordHash != "" && !strings.HasPrefix(passwordHash, "$argon2id$") {
		hashed, err := HashVaultPassword(passwordHash)
		if err != nil {
			return nil, err
		}
		passwordHash = hashed
	}
	if passwordHash != "" && !validArgon2idPHC(passwordHash) {
		return nil, errors.New("draw: DRAW_VAULT_PASSWORD must be an Argon2id PHC string or plaintext secret")
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultVaultMaxAttempts
	}
	lockout := cfg.Lockout
	if lockout <= 0 {
		lockout = defaultVaultLockout
	}
	return &Vault{
		store: store, passwordHash: passwordHash, maxAttempts: maxAttempts,
		lockout: lockout, watermarkTTL: defaultVaultWatermarkTTL, now: time.Now,
	}, nil
}

// HashVaultPassword returns an Argon2id PHC verifier with a fresh random salt.
func HashVaultPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("draw: empty vault password")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("draw: vault salt: %w", err)
	}
	hash := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	return fmt.Sprintf("$argon2id$v=%d$m=65536,t=3,p=4$%s$%s", argon2.Version,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), nil
}

func (v *Vault) Preview(ctx context.Context, request VaultRequest) (VaultPreview, error) {
	request.Actor = strings.TrimSpace(request.Actor)
	request.TenantID = strings.TrimSpace(request.TenantID)
	request.DrawID = strings.TrimSpace(request.DrawID)
	request.Reason = strings.TrimSpace(request.Reason)
	request.IP = normalizeIP(request.IP)
	if request.Actor == "" || request.TenantID == "" || request.DrawID == "" || request.Reason == "" || len(request.Reason) > 500 {
		if err := v.audit(ctx, request, "invalid_request", time.Time{}); err != nil {
			return VaultPreview{}, err
		}
		return VaultPreview{}, ErrInvalidInput
	}
	if request.Password == "" {
		if err := v.audit(ctx, request, "invalid_password", time.Time{}); err != nil {
			return VaultPreview{}, err
		}
		return VaultPreview{}, ErrInvalidInput
	}
	if v.passwordHash == "" {
		if err := v.audit(ctx, request, "not_configured", time.Time{}); err != nil {
			return VaultPreview{}, err
		}
		return VaultPreview{}, ErrVaultNotConfigured
	}
	locked, err := v.reserveAttempt(ctx, request.Actor, request.IP)
	if err != nil {
		return VaultPreview{}, err
	}
	if locked {
		if err := v.audit(ctx, request, "locked", time.Time{}); err != nil {
			return VaultPreview{}, err
		}
		return VaultPreview{}, ErrVaultLocked
	}
	if !verifyArgon2id(v.passwordHash, request.Password) {
		if err := v.audit(ctx, request, "invalid_password", time.Time{}); err != nil {
			return VaultPreview{}, err
		}
		return VaultPreview{}, ErrVaultPassword
	}
	if err := v.recordSuccess(ctx, request.Actor, request.IP); err != nil {
		return VaultPreview{}, err
	}

	preview, err := v.store.preview(ctx, request.TenantID, request.DrawID)
	if err != nil {
		outcome := "error"
		if errors.Is(err, pgx.ErrNoRows) {
			outcome = "not_found"
		}
		if auditErr := v.audit(ctx, request, outcome, time.Time{}); auditErr != nil {
			return VaultPreview{}, auditErr
		}
		return VaultPreview{}, err
	}
	now := v.now().UTC()
	expires := now.Add(v.watermarkTTL)
	watermark := Watermark{
		Text:     fmt.Sprintf("CONFIDENTIAL draw=%s actor=%s expires=%s", request.DrawID, request.Actor, expires.Format(time.RFC3339)),
		IssuedAt: now, ExpiresAt: expires, TTLSeconds: int(v.watermarkTTL / time.Second),
	}
	if err := v.audit(ctx, request, "success", expires); err != nil {
		return VaultPreview{}, err
	}
	preview.Watermark = watermark
	return preview, nil
}

func (s *Store) preview(ctx context.Context, tenantID, drawID string) (VaultPreview, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return VaultPreview{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		return VaultPreview{}, err
	}
	draw, err := scanDraw(tx.QueryRow(ctx, `SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE`, tenantID, drawID))
	if err != nil {
		return VaultPreview{}, err
	}
	var result, serverSeed, nonce, resultCommitment string
	if err := tx.QueryRow(ctx, `SELECT result, server_seed, nonce, commitment FROM `+s.table("draw_results")+` WHERE draw_id=$1`, drawID).Scan(&result, &serverSeed, &nonce, &resultCommitment); err != nil {
		return VaultPreview{}, err
	}
	input := CreateDrawInput{
		ID: draw.ID, TenantID: draw.TenantID, GameID: draw.GameID, TableID: draw.TableID,
		PeriodNo: draw.PeriodNo, RoundNo: draw.RoundNo, Result: result,
		BettingOpensAt: draw.BettingOpensAt, BettingClosesAt: draw.BettingClosesAt, DrawAt: draw.DrawAt,
	}
	if resultCommitment != draw.Commitment || !VerifyCommitment(input, serverSeed, nonce, draw.Commitment) {
		return VaultPreview{}, ErrCommitmentMismatch
	}
	if err := tx.Commit(ctx); err != nil {
		return VaultPreview{}, err
	}
	return VaultPreview{RevealedDraw: RevealedDraw{Draw: draw, Result: result, ServerSeed: serverSeed, Nonce: nonce}}, nil
}

func (v *Vault) audit(ctx context.Context, request VaultRequest, outcome string, expires time.Time) error {
	var expiresArg any
	if !expires.IsZero() {
		expiresArg = expires
	}
	_, err := v.store.pool.Exec(ctx, `
		INSERT INTO `+v.store.table("draw_vault_audits")+
		` (actor, tenant_id, draw_id, accessed_at, ip, reason, outcome, watermark_expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		request.Actor, request.TenantID, request.DrawID, v.now().UTC(), request.IP, request.Reason, outcome, expiresArg)
	if err != nil {
		return fmt.Errorf("draw: audit vault access: %w", err)
	}
	return nil
}

func (v *Vault) reserveAttempt(ctx context.Context, actor, ip string) (bool, error) {
	tx, err := v.store.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO `+v.store.table("draw_vault_rate_limits")+` (actor, ip, failed_attempts)
		VALUES ($1, $2, 0) ON CONFLICT (actor, ip) DO NOTHING`, actor, ip); err != nil {
		return false, err
	}
	var attempts int
	var lockedUntil *time.Time
	var dbNow time.Time
	if err := tx.QueryRow(ctx, `
		SELECT failed_attempts, locked_until, now()
		FROM `+v.store.table("draw_vault_rate_limits")+`
		WHERE actor=$1 AND ip=$2 FOR UPDATE`, actor, ip).Scan(&attempts, &lockedUntil, &dbNow); err != nil {
		return false, err
	}
	if lockedUntil != nil && lockedUntil.After(dbNow) {
		return true, tx.Commit(ctx)
	}
	if lockedUntil != nil {
		attempts = 0
	}
	attempts++
	if _, err := tx.Exec(ctx, `
		UPDATE `+v.store.table("draw_vault_rate_limits")+`
		SET failed_attempts=$3::integer,
		    locked_until=CASE WHEN $3::integer >= $4::integer THEN now() + ($5::bigint * interval '1 microsecond') END
		WHERE actor=$1 AND ip=$2`, actor, ip, attempts, v.maxAttempts, v.lockout.Microseconds()); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

func (v *Vault) recordSuccess(ctx context.Context, actor, ip string) error {
	_, err := v.store.pool.Exec(ctx, `DELETE FROM `+v.store.table("draw_vault_rate_limits")+` WHERE actor=$1 AND ip=$2`, actor, ip)
	return err
}

func verifyArgon2id(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return false
	}
	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return false
	}
	if memory == 0 || memory > maxVaultMemoryKiB || iterations == 0 || iterations > maxVaultTime || threads == 0 || threads > maxVaultThreads {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, iterations, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func validArgon2idPHC(encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return false
	}
	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return false
	}
	if memory == 0 || memory > maxVaultMemoryKiB || iterations == 0 || iterations > maxVaultTime || threads == 0 || threads > maxVaultThreads {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	return err == nil && len(hash) >= 16 && len(hash) <= 64
}

func normalizeIP(value string) string {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return value
}
