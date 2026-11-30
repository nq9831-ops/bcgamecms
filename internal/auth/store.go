package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bcgame/internal/cryptox"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const lockoutDuration = 15 * time.Minute

type Store struct {
	pool            *pgxpool.Pool
	keys            *cryptox.Keyring
	kycIndexKey     []byte
	now             func() time.Time
	fileStore       KYCFileStore
	livenessChecker LivenessChecker
	kycExpiry       time.Duration
	fileOpGate      chan struct{}
	schema          string
}

func newFileOpGate() chan struct{} {
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	return gate
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, now: time.Now, kycExpiry: defaultKYCPendingTTL, fileOpGate: newFileOpGate()}
}

// WithKeyring returns a store copy configured for PII and TOTP decryption.
func (s *Store) WithKeyring(keys *cryptox.Keyring) *Store {
	configured := *s
	configured.keys = keys
	return &configured
}

// WithKYCIndexKey returns a store copy configured for HMAC KYC blind indexes.
func (s *Store) WithKYCIndexKey(key []byte) *Store {
	configured := *s
	configured.kycIndexKey = append([]byte(nil), key...)
	return &configured
}

// NewStoreWithSchema builds a store whose auth tables are schema-qualified.
func NewStoreWithSchema(pool *pgxpool.Pool, schema string) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("auth: nil pool")
	}
	if !validAuthSchema(schema) {
		return nil, fmt.Errorf("auth: invalid schema %q", schema)
	}
	return &Store{pool: pool, schema: schema, now: time.Now, kycExpiry: defaultKYCPendingTTL, fileOpGate: newFileOpGate()}, nil
}

func (s *Store) table(name string) string {
	if s.schema == "" {
		return name
	}
	return pgx.Identifier{s.schema, name}.Sanitize()
}

// GetUserTenant resolves the tenant that owns a user.
func (s *Store) GetUserTenant(ctx context.Context, userID string) (string, error) {
	var tenantID string
	if err := s.pool.QueryRow(ctx, `SELECT tenant_id FROM `+s.table("users")+` WHERE id=$1`, userID).Scan(&tenantID); err != nil {
		return "", err
	}
	return tenantID, nil
}

func validAuthSchema(value string) bool {
	if value == "" || len(value) > 63 {
		return false
	}
	for i, char := range value {
		if char == '_' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' {
			continue
		}
		if i > 0 && char >= '0' && char <= '9' {
			continue
		}
		return false
	}
	return true
}

// NewStoreWithFiles builds a KYC-capable store with a local upload directory.
func NewStoreWithFiles(pool *pgxpool.Pool, filesDir string) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("auth: nil pool")
	}
	files, err := NewLocalKYCFileStore(filesDir)
	if err != nil {
		return nil, err
	}
	return NewStoreWithFileStore(pool, files)
}

// NewStoreWithFileStore builds a KYC-capable store with an injected backend.
func NewStoreWithFileStore(pool *pgxpool.Pool, files KYCFileStore) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("auth: nil pool")
	}
	if files == nil {
		return nil, ErrKYCFileNotConfigured
	}
	return &Store{pool: pool, fileStore: files, now: time.Now, kycExpiry: defaultKYCPendingTTL, fileOpGate: newFileOpGate()}, nil
}

// WithFileStore returns a schema-preserving copy with a private file backend.
func (s *Store) WithFileStore(files KYCFileStore) *Store {
	configured := *s
	if files != nil {
		configured.fileStore = files
		configured.fileOpGate = newFileOpGate()
	}
	return &configured
}

type credential struct {
	userID         string
	passwordHash   string
	failedAttempts int
	lockedUntil    *time.Time
}

// CreateUser inserts a user and their credential in one transaction. A
// duplicate username (case-insensitive) returns ErrUsernameTaken.
func (s *Store) CreateUser(ctx context.Context, tenantID, username, passwordHash string) (string, error) {
	return s.createUser(ctx, tenantID, username, passwordHash, "")
}

func (s *Store) CreateUserWithRegistration(ctx context.Context, tenantID, username, passwordHash, idempotencyKey string) (string, error) {
	return s.createUser(ctx, tenantID, username, passwordHash, idempotencyKey)
}

func (s *Store) createUser(ctx context.Context, tenantID, username, passwordHash, claimKey string) (string, error) {
	id := ulid.Make().String()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, tenant_id, username) VALUES ($1, $2, $3)`,
		id, tenantID, username); err != nil {
		if isUniqueViolation(err) {
			return "", ErrUsernameTaken
		}
		return "", fmt.Errorf("auth: insert user: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO user_credentials (user_id, password_hash) VALUES ($1, $2)`,
		id, passwordHash); err != nil {
		return "", fmt.Errorf("auth: insert credential: %w", err)
	}
	if claimKey != "" {
		tag, err := tx.Exec(ctx, `
			UPDATE `+s.table("registration_idempotency")+`
			SET user_id=$3,updated_at=now()
			WHERE tenant_id=$1 AND idempotency_key=$2 AND status=1 AND user_id IS NULL`,
			tenantID, claimKey, id)
		if err != nil {
			return "", fmt.Errorf("auth: attach registration claim: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return "", ErrRegistrationConflict
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("auth: commit: %w", err)
	}
	return id, nil
}

// GetCredential looks up the credential by lower(username). A missing user
// returns ErrInvalidCredentials so callers cannot enumerate accounts.
func (s *Store) GetCredential(ctx context.Context, tenantID, username string) (credential, error) {
	var c credential
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, c.password_hash, c.failed_attempts, c.locked_until
		FROM users u
		JOIN user_credentials c ON c.user_id = u.id
		WHERE u.tenant_id = $1 AND lower(u.username) = lower($2)`,
		tenantID, username).Scan(&c.userID, &c.passwordHash, &c.failedAttempts, &c.lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return credential{}, ErrInvalidCredentials
	}
	if err != nil {
		return credential{}, fmt.Errorf("auth: get credential: %w", err)
	}
	return c, nil
}

// LoginLockedUntil returns the current login lock for a user, if any.
func (s *Store) LoginLockedUntil(ctx context.Context, userID string) (*time.Time, error) {
	var lockedUntil *time.Time
	err := s.pool.QueryRow(ctx, `SELECT locked_until FROM user_credentials WHERE user_id=$1`, userID).Scan(&lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth: get login lock: %w", err)
	}
	return lockedUntil, nil
}

// RecordLoginFailure increments failed_attempts and locks for lockoutDuration
// once the threshold (5) is reached.
func (s *Store) RecordLoginFailure(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE user_credentials
		SET failed_attempts = failed_attempts + 1,
		    locked_until = CASE WHEN failed_attempts + 1 >= 5 THEN now() + $2 ELSE locked_until END,
		    updated_at = now()
		WHERE user_id = $1`,
		userID, lockoutDuration)
	if err != nil {
		return fmt.Errorf("auth: record failure: %w", err)
	}
	return nil
}

func (s *Store) ClearLoginFailures(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE user_credentials SET failed_attempts = 0, locked_until = NULL, updated_at = now()
		WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("auth: clear failures: %w", err)
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, sessionID, userID string, refreshHash []byte, familyID string, expiresAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (id, user_id, ua_hash, refresh_hash, family_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		sessionID, userID, emptyUAHash, refreshHash, familyID, expiresAt)
	if err != nil {
		return fmt.Errorf("auth: create session: %w", err)
	}
	return nil
}

// emptyUAHash is the SHA-256 of an empty UA string; session binding (AUTH-024)
// is deferred past the M1 slice.
var emptyUAHash = []byte{0xe3, 0xb0, 0xc4, 0x42, 0x98, 0xfc, 0x1c, 0x14, 0x9a, 0xfb, 0xf4, 0xc8, 0x99, 0x6f, 0xb9, 0x24, 0x27, 0xae, 0x41, 0xe4, 0x64, 0x9b, 0x93, 0x4c, 0xa4, 0x95, 0x99, 0x1b, 0x78, 0x52, 0xb8, 0x55}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
