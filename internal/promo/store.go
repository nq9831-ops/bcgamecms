package promo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/ledger"
)

const (
	CampaignTypeFirstDeposit int16 = 1
	CampaignTypeReload       int16 = 2
	CampaignTypeCoupon       int16 = 3

	CampaignStatusDraft           int16 = 1
	CampaignStatusPendingApproval int16 = 2
	CampaignStatusActive          int16 = 3
	CampaignStatusPaused          int16 = 4
	CampaignStatusEnded           int16 = 5
	CampaignStatusRejected        int16 = 6

	CouponStatusUnused  int16 = 1
	CouponStatusUsed    int16 = 2
	CouponStatusExpired int16 = 3

	GrantStatusPending   int16 = 1
	GrantStatusIssued    int16 = 2
	GrantStatusReclaimed int16 = 3

	WageringStatusActive    int16 = 1
	WageringStatusCompleted int16 = 2
)

var (
	ErrInvalidArgument       = errors.New("promo: invalid argument")
	ErrDepositEventConflict  = errors.New("promo: deposit event conflict")
	ErrCampaignNotActive     = errors.New("promo: campaign not active")
	ErrUserLimitReached      = errors.New("promo: user limit reached")
	ErrLedgerUnavailable     = errors.New("promo: ledger unavailable")
	ErrWageringIncomplete    = errors.New("promo: wagering incomplete")
	ErrTurnoverEventConflict = errors.New("promo: turnover event conflict")
)

// Grant is the immutable reward snapshot plus its issuance state.
type Grant struct {
	ID             string
	TenantID       string
	UserID         string
	CampaignID     string
	CouponID       *string
	RewardMinor    int64
	Currency       string
	Status         int16
	IdempotencyKey string
	JournalNo      string
	ExpireAt       time.Time
	IssuedAt       *time.Time
}

// ClaimPolicy gates campaign claims. The responsible-gambling service
// satisfies it. It runs after the pending-grant recovery branch and before any
// eligibility check, so a retry that resumes an already-committed grant still
// succeeds even if a restriction was added after the original attempt.
type ClaimPolicy interface {
	CheckPromotionClaim(ctx context.Context, tenantID, userID string) error
}

// Store holds the promotion database pool.
type Store struct {
	pool        *pgxpool.Pool
	claimPolicy ClaimPolicy
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// WithClaimPolicy returns a shallow copy of the store with the claim gate
// installed. The receiver is left unchanged so callers can share a base store;
// a nil policy disables the gate.
func (s *Store) WithClaimPolicy(policy ClaimPolicy) *Store {
	clone := *s
	clone.claimPolicy = policy
	return &clone
}

type depositEvent struct {
	ID             string
	UserID         string
	Currency       string
	AmountMinor    int64
	CreatedAt      time.Time
	IsFirstDeposit bool
	Replay         bool
}

type depositCampaign struct {
	ID           string
	Type         int16
	Rules        []byte
	PerUserLimit int
}

// EvaluateDeposit registers a successful deposit once, evaluates its campaign
// snapshot in one local transaction, and issues each resulting grant after that
// transaction commits. A duplicate resumes only grants belonging to the event.
func (s *Store) EvaluateDeposit(ctx context.Context, lg *ledger.Store, tenantID, userID, currency string, amountMinor int64, depositOrderID string) ([]Grant, error) {
	if tenantID == "" || userID == "" || currency == "" || depositOrderID == "" || amountMinor <= 0 {
		return nil, fmt.Errorf("%w: tenant, user, currency and deposit order are required; amount must be positive", ErrInvalidArgument)
	}
	if lg == nil {
		return nil, fmt.Errorf("%w: ledger is required", ErrInvalidArgument)
	}

	grants, err := s.prepareDeposit(ctx, tenantID, userID, currency, amountMinor, depositOrderID)
	if err != nil {
		return nil, err
	}

	issued := make([]Grant, 0, len(grants))
	var errs []error
	for _, grant := range grants {
		grant, err = s.issueGrant(ctx, lg, grant)
		if err != nil {
			// Zero-requirement issuance can commit locally and then fail only its
			// immediate release. Preserve that issued grant as the retry credential.
			if grant.Status == GrantStatusIssued {
				issued = append(issued, grant)
			}
			errs = append(errs, fmt.Errorf("promo: issue grant %s: %w", grant.ID, err))
			continue
		}
		issued = append(issued, grant)
	}
	return issued, errors.Join(errs...)
}

func (s *Store) prepareDeposit(ctx context.Context, tenantID, userID, currency string, amountMinor int64, depositOrderID string) ([]Grant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("promo: begin deposit evaluation: %w", err)
	}
	defer tx.Rollback(ctx)

	// All events for a tenant/user are serialized, including events that do not
	// match a campaign. Advisory locks avoid coupling the promo schema to users.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(31) || $2, 17))`, tenantID, userID); err != nil {
		return nil, fmt.Errorf("promo: lock deposit user: %w", err)
	}

	event, err := registerDepositEvent(ctx, tx, tenantID, userID, currency, amountMinor, depositOrderID)
	if err != nil {
		return nil, err
	}

	grants, err := s.depositGrants(ctx, tx, event, tenantID, userID, currency, amountMinor, depositOrderID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("promo: commit deposit evaluation: %w", err)
	}
	return grants, nil
}

// depositGrants returns the event's existing grants on replay and creates the
// campaign snapshot for a newly registered event otherwise.
func (s *Store) depositGrants(ctx context.Context, tx pgx.Tx, event depositEvent, tenantID, userID, currency string, amountMinor int64, depositOrderID string) ([]Grant, error) {
	if event.Replay {
		return loadDepositGrants(ctx, tx, tenantID, userID, depositOrderID)
	}

	rows, err := tx.Query(ctx, `
		SELECT id,type,rules,per_user_limit FROM promo_campaigns
		WHERE tenant_id=$1 AND status=$2 AND type IN ($3,$4)
			AND start_at<=$5 AND end_at>$5
		ORDER BY code,id`, tenantID, CampaignStatusActive, CampaignTypeFirstDeposit, CampaignTypeReload, event.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("promo: query active campaigns: %w", err)
	}
	campaigns, err := collectDepositCampaigns(ctx, rows)
	if err != nil {
		return nil, err
	}

	grants := make([]Grant, 0, len(campaigns))
	for _, campaign := range campaigns {
		rules, err := parseRules(campaign.Type, campaign.Rules)
		if err != nil {
			return nil, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
		}
		if amountMinor < rules.Trigger.MinAmountMinor ||
			(rules.Trigger.MaxAmountMinor != 0 && amountMinor > rules.Trigger.MaxAmountMinor) ||
			(campaign.Type == CampaignTypeFirstDeposit && !event.IsFirstDeposit) {
			continue
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(31) || $2 || chr(31) || $3, 23))`,
			tenantID, userID, campaign.ID); err != nil {
			return nil, fmt.Errorf("promo: lock campaign %s: %w", campaign.ID, err)
		}
		var existing int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM promo_grants WHERE tenant_id=$1 AND user_id=$2 AND campaign_id=$3`,
			tenantID, userID, campaign.ID).Scan(&existing); err != nil {
			return nil, fmt.Errorf("promo: count campaign %s grants: %w", campaign.ID, err)
		}
		if existing >= campaign.PerUserLimit {
			continue
		}
		reward, err := rewardMinor(amountMinor, rules)
		if err != nil {
			return nil, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
		}
		required, err := wageringRequired(reward, rules)
		if err != nil {
			return nil, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
		}
		expireAt, err := depositGrantExpiry(event.CreatedAt, rules.Constraint.ExpireSeconds)
		if err != nil {
			return nil, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
		}
		grant := Grant{
			ID:             ulid.Make().String(),
			TenantID:       tenantID,
			UserID:         userID,
			CampaignID:     campaign.ID,
			RewardMinor:    reward,
			Currency:       currency,
			Status:         GrantStatusPending,
			IdempotencyKey: "promo:" + depositOrderID + ":" + campaign.ID,
			JournalNo:      "",
			ExpireAt:       expireAt,
		}
		grant.JournalNo = "promo-grant:" + grant.ID
		if _, err := tx.Exec(ctx, `
			INSERT INTO promo_grants
				(id,tenant_id,user_id,campaign_id,reward_minor,currency,status,idempotency_key,journal_no,expire_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			grant.ID, grant.TenantID, grant.UserID, grant.CampaignID, grant.RewardMinor,
			grant.Currency, grant.Status, grant.IdempotencyKey, grant.JournalNo, grant.ExpireAt); err != nil {
			return nil, fmt.Errorf("promo: create grant for campaign %s: %w", campaign.ID, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO promo_wagering (grant_id,required_minor,status) VALUES ($1,$2,1)`, grant.ID, required); err != nil {
			return nil, fmt.Errorf("promo: create wagering for grant %s: %w", grant.ID, err)
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

func registerDepositEvent(ctx context.Context, tx pgx.Tx, tenantID, userID, currency string, amountMinor int64, depositOrderID string) (depositEvent, error) {
	event, err := readDepositEvent(ctx, tx, tenantID, depositOrderID)
	if err == nil {
		if event.UserID != userID || event.Currency != currency || event.AmountMinor != amountMinor {
			return depositEvent{}, fmt.Errorf("%w: tenant/order already has a different user, currency or amount", ErrDepositEventConflict)
		}
		event.Replay = true
		return event, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return depositEvent{}, fmt.Errorf("promo: read deposit event: %w", err)
	}

	var first bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM promo_deposit_events WHERE tenant_id=$1 AND user_id=$2)`, tenantID, userID).Scan(&first); err != nil {
		return depositEvent{}, fmt.Errorf("promo: determine first deposit: %w", err)
	}
	event = depositEvent{ID: ulid.Make().String(), UserID: userID, Currency: currency, AmountMinor: amountMinor, IsFirstDeposit: first}
	err = tx.QueryRow(ctx, `
		INSERT INTO promo_deposit_events (id,tenant_id,deposit_order_id,user_id,currency,amount_minor)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (tenant_id,deposit_order_id) DO NOTHING
		RETURNING created_at`,
		event.ID, tenantID, depositOrderID, userID, currency, amountMinor).Scan(&event.CreatedAt)
	if err == nil {
		event.CreatedAt = event.CreatedAt.UTC()
		return event, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return depositEvent{}, fmt.Errorf("promo: register deposit event: %w", err)
	}

	// A different user does not share this caller's advisory lock. If that user
	// won the unique-key race, compare the committed payload before classifying it.
	event, err = readDepositEvent(ctx, tx, tenantID, depositOrderID)
	if err != nil {
		return depositEvent{}, fmt.Errorf("promo: read conflicting deposit event: %w", err)
	}
	if event.UserID != userID || event.Currency != currency || event.AmountMinor != amountMinor {
		return depositEvent{}, fmt.Errorf("%w: tenant/order already has a different user, currency or amount", ErrDepositEventConflict)
	}
	event.Replay = true
	return event, nil
}

func readDepositEvent(ctx context.Context, tx pgx.Tx, tenantID, depositOrderID string) (depositEvent, error) {
	var event depositEvent
	err := tx.QueryRow(ctx, `
		SELECT id,user_id,currency,amount_minor,created_at FROM promo_deposit_events
		WHERE tenant_id=$1 AND deposit_order_id=$2`, tenantID, depositOrderID).
		Scan(&event.ID, &event.UserID, &event.Currency, &event.AmountMinor, &event.CreatedAt)
	if err != nil {
		return depositEvent{}, err
	}
	event.CreatedAt = event.CreatedAt.UTC()
	return event, nil
}

func collectDepositCampaigns(ctx context.Context, rows pgx.Rows) ([]depositCampaign, error) {
	defer rows.Close()
	var campaigns []depositCampaign
	for rows.Next() {
		var campaign depositCampaign
		var perUserLimit int16
		if err := rows.Scan(&campaign.ID, &campaign.Type, &campaign.Rules, &perUserLimit); err != nil {
			return nil, fmt.Errorf("promo: scan campaign: %w", err)
		}
		campaign.PerUserLimit = int(perUserLimit)
		campaigns = append(campaigns, campaign)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("promo: iterate campaigns: %w", err)
	}
	return campaigns, nil
}

func loadDepositGrants(ctx context.Context, tx pgx.Tx, tenantID, userID, depositOrderID string) ([]Grant, error) {
	prefix := "promo:" + depositOrderID + ":"
	rows, err := tx.Query(ctx, `
		SELECT g.id,g.tenant_id,g.user_id,g.campaign_id,g.coupon_id,g.reward_minor,g.currency,g.status,
			g.idempotency_key,g.journal_no,g.expire_at,g.issued_at
		FROM promo_grants g
		WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.coupon_id IS NULL
			AND EXISTS (
				SELECT 1 FROM promo_campaigns c
				WHERE c.id=g.campaign_id AND g.idempotency_key=$3 || c.id)
		ORDER BY g.created_at,g.id`, tenantID, userID, prefix)
	if err != nil {
		return nil, fmt.Errorf("promo: load deposit grants: %w", err)
	}
	defer rows.Close()
	grants := make([]Grant, 0)
	for rows.Next() {
		grant, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("promo: iterate deposit grants: %w", err)
	}
	return grants, nil
}

func depositGrantExpiry(at time.Time, seconds int64) (time.Time, error) {
	if seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
		return time.Time{}, fmt.Errorf("promo: expiry duration overflows time.Duration")
	}
	return at.Add(time.Duration(seconds) * time.Second), nil
}

// issueGrant reconciles a committed ledger journal and then conditionally
// advances the local grant. No promo transaction spans a ledger call.
func (s *Store) issueGrant(ctx context.Context, lg *ledger.Store, grant Grant) (Grant, error) {
	if lg == nil {
		return grant, fmt.Errorf("%w: ledger is required", ErrInvalidArgument)
	}
	current, err := s.loadGrantForUpdate(ctx, grant.ID)
	if err != nil {
		return grant, err
	}
	grant = current
	if grant.Status != GrantStatusPending {
		if grant.Status == GrantStatusIssued {
			return s.releaseZeroWageringGrant(ctx, lg, grant)
		}
		return grant, nil
	}

	exists, err := lg.JournalExists(ctx, grant.JournalNo)
	if err != nil {
		return grant, fmt.Errorf("%w: check journal %s: %w", ErrLedgerUnavailable, grant.JournalNo, err)
	}
	if !exists {
		walletID, err := lg.CreateAccount(ctx, grant.TenantID, grant.UserID, grant.Currency)
		if err != nil {
			return grant, fmt.Errorf("%w: create wallet for grant %s: %w", ErrLedgerUnavailable, grant.ID, err)
		}
		expenseID, err := lg.EnsurePlatformAccount(ctx, grant.TenantID, "PLATFORM_PROMO_EXPENSE", grant.Currency)
		if err != nil {
			return grant, fmt.Errorf("%w: create promo expense for grant %s: %w", ErrLedgerUnavailable, grant.ID, err)
		}
		_, postErr := lg.Post(ctx, ledger.PostParams{
			TenantID: grant.TenantID, JournalNo: grant.JournalNo, BizType: "bonus", BizRef: grant.ID,
			Currency: grant.Currency, OperatorType: 1, OperatorID: "promo",
			Entries: []ledger.Entry{
				{AccountID: expenseID, Bucket: 1, Direction: "D", Amount: grant.RewardMinor},
				{AccountID: walletID, Bucket: 4, Direction: "C", Amount: grant.RewardMinor},
			},
		})
		if postErr != nil {
			exists, checkErr := lg.JournalExists(ctx, grant.JournalNo)
			if checkErr != nil {
				return grant, fmt.Errorf("%w: reconcile journal %s after post failure (%v): %w", ErrLedgerUnavailable, grant.JournalNo, postErr, checkErr)
			}
			if !exists {
				return grant, fmt.Errorf("%w: post grant %s: %w", ErrLedgerUnavailable, grant.ID, postErr)
			}
		}
	}
	issued, err := s.markGrantIssued(ctx, grant)
	if err != nil {
		return issued, err
	}
	return s.releaseZeroWageringGrant(ctx, lg, issued)
}

// releaseZeroWageringGrant runs only after issuance has committed. Replays of
// an issued grant also pass through here so an interrupted immediate release can
// recover without issuing another grant journal.
func (s *Store) releaseZeroWageringGrant(ctx context.Context, lg *ledger.Store, grant Grant) (Grant, error) {
	var required int64
	if err := s.pool.QueryRow(ctx, `SELECT required_minor FROM promo_wagering WHERE grant_id=$1`, grant.ID).Scan(&required); err != nil {
		return grant, fmt.Errorf("promo: read wagering for issued grant %s: %w", grant.ID, err)
	}
	if required == 0 {
		if err := s.Release(ctx, lg, grant.TenantID, grant.UserID, grant.ID); err != nil {
			return grant, err
		}
	}
	return grant, nil
}

func (s *Store) loadGrantForUpdate(ctx context.Context, grantID string) (Grant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: begin grant read: %w", err)
	}
	defer tx.Rollback(ctx)
	grant, err := scanGrant(tx.QueryRow(ctx, `
		SELECT id,tenant_id,user_id,campaign_id,coupon_id,reward_minor,currency,status,
			idempotency_key,journal_no,expire_at,issued_at
		FROM promo_grants WHERE id=$1 FOR UPDATE`, grantID))
	if err != nil {
		return Grant{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Grant{}, fmt.Errorf("promo: commit grant read: %w", err)
	}
	return grant, nil
}

func (s *Store) markGrantIssued(ctx context.Context, grant Grant) (Grant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return grant, fmt.Errorf("promo: begin grant issue update: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE promo_grants SET status=2,issued_at=COALESCE(issued_at,now()),updated_at=now()
		WHERE id=$1 AND status=1`, grant.ID); err != nil {
		return grant, fmt.Errorf("promo: mark grant %s issued: %w", grant.ID, err)
	}
	current, err := scanGrant(tx.QueryRow(ctx, `
		SELECT id,tenant_id,user_id,campaign_id,coupon_id,reward_minor,currency,status,
			idempotency_key,journal_no,expire_at,issued_at
		FROM promo_grants WHERE id=$1`, grant.ID))
	if err != nil {
		return grant, err
	}
	if err := tx.Commit(ctx); err != nil {
		return grant, fmt.Errorf("promo: commit grant issue update: %w", err)
	}
	return current, nil
}

func scanGrant(row pgx.Row) (Grant, error) {
	var grant Grant
	if err := row.Scan(&grant.ID, &grant.TenantID, &grant.UserID, &grant.CampaignID, &grant.CouponID,
		&grant.RewardMinor, &grant.Currency, &grant.Status, &grant.IdempotencyKey,
		&grant.JournalNo, &grant.ExpireAt, &grant.IssuedAt); err != nil {
		return Grant{}, fmt.Errorf("promo: scan grant: %w", err)
	}
	grant.ExpireAt = grant.ExpireAt.UTC()
	if grant.IssuedAt != nil {
		issuedAt := grant.IssuedAt.UTC()
		grant.IssuedAt = &issuedAt
	}
	return grant, nil
}
