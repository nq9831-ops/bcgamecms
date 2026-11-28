package promo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/ledger"
)

var (
	ErrCouponAlreadyRedeemed = errors.New("promo: coupon already redeemed")
	ErrCouponExpired         = errors.New("promo: coupon expired")
	ErrCouponNotFound        = errors.New("promo: coupon not found")
	ErrCouponNotAssigned     = errors.New("promo: coupon not assigned")
)

type couponSnapshot struct {
	ID         string
	TenantID   string
	CampaignID string
	UserID     *string
	Status     int16
	ExpireAt   time.Time
	Campaign   couponCampaign
	Now        time.Time
}

type couponCampaign struct {
	ID           string
	Type         int16
	Status       int16
	Rules        []byte
	PerUserLimit int
	Currency     string
	StartAt      time.Time
	EndAt        time.Time
}

// RedeemCoupon atomically occupies a coupon and records its pending grant, then
// issues that grant through the ledger Saga. A used coupon resumes only its
// owner's pending grant; issued and reclaimed grants cannot be redeemed again.
func (s *Store) RedeemCoupon(ctx context.Context, lg *ledger.Store, tenantID, userID, code string) (Grant, error) {
	if tenantID == "" || userID == "" || code == "" {
		return Grant{}, fmt.Errorf("%w: tenant, user and coupon code are required", ErrInvalidArgument)
	}
	if lg == nil {
		return Grant{}, fmt.Errorf("%w: ledger is required", ErrInvalidArgument)
	}

	coupon, err := loadCoupon(ctx, s.pool, tenantID, code)
	if err != nil {
		return Grant{}, err
	}
	var grant Grant
	switch coupon.Status {
	case CouponStatusExpired:
		return Grant{}, fmt.Errorf("%w: coupon %s", ErrCouponExpired, coupon.ID)
	case CouponStatusUsed:
		grant, err = loadPendingCouponGrant(ctx, s.pool, coupon, userID)
	default:
		grant, err = s.prepareCouponRedemption(ctx, coupon, userID)
	}
	if err != nil {
		return grant, err
	}

	issued, err := s.issueGrant(ctx, lg, grant)
	if err != nil {
		if issued.ID == "" {
			// Preserve the committed retry credential even if issuance could not
			// reload its current row (for example, during a database outage).
			issued = grant
		}
		return issued, fmt.Errorf("promo: issue coupon grant %s: %w", grant.ID, err)
	}
	// issueGrant deliberately leaves every non-pending grant unchanged. Coupon
	// redemption is stricter: only this call's pending-to-issued transition is a
	// success, including when a concurrent retry completed the same transition.
	if issued.Status != GrantStatusIssued {
		return issued, fmt.Errorf("%w: coupon %s grant is %d", ErrCouponAlreadyRedeemed, coupon.ID, issued.Status)
	}
	return issued, nil
}

func (s *Store) prepareCouponRedemption(ctx context.Context, initial couponSnapshot, userID string) (Grant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: begin coupon redemption: %w", err)
	}
	defer tx.Rollback(ctx)

	// Different coupons competing for one user's campaign allowance share this
	// lock. The coupon row lock then serializes different users racing for a
	// public coupon.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(31) || $2 || chr(31) || $3, 23))`,
		initial.TenantID, userID, initial.CampaignID); err != nil {
		return Grant{}, fmt.Errorf("promo: lock coupon campaign %s: %w", initial.CampaignID, err)
	}
	coupon, err := loadCouponForUpdate(ctx, tx, initial.TenantID, initial.ID)
	if err != nil {
		return Grant{}, err
	}

	switch coupon.Status {
	case CouponStatusExpired:
		return Grant{}, fmt.Errorf("%w: coupon %s", ErrCouponExpired, coupon.ID)
	case CouponStatusUsed:
		// Never carry the local write transaction into a ledger call. The loaded
		// pending grant is issued by RedeemCoupon after this rollback.
		if err := tx.Rollback(ctx); err != nil {
			return Grant{}, fmt.Errorf("promo: rollback concurrent coupon redemption: %w", err)
		}
		return loadPendingCouponGrant(ctx, s.pool, coupon, userID)
	}
	if coupon.UserID != nil && *coupon.UserID != userID {
		return Grant{}, fmt.Errorf("%w: coupon %s belongs to another user", ErrCouponNotAssigned, coupon.ID)
	}
	campaign := coupon.Campaign
	if campaign.Type != CampaignTypeCoupon || campaign.Status != CampaignStatusActive ||
		campaign.StartAt.After(coupon.Now) || !campaign.EndAt.After(coupon.Now) {
		return Grant{}, fmt.Errorf("%w: coupon campaign %s", ErrCampaignNotActive, campaign.ID)
	}
	if !coupon.Now.Before(coupon.ExpireAt) {
		if _, err := tx.Exec(ctx, `
			UPDATE promo_coupons SET status=3
			WHERE id=$1 AND tenant_id=$2 AND status=1`, coupon.ID, coupon.TenantID); err != nil {
			return Grant{}, fmt.Errorf("promo: expire coupon %s: %w", coupon.ID, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return Grant{}, fmt.Errorf("promo: commit coupon expiry: %w", err)
		}
		return Grant{}, fmt.Errorf("%w: coupon %s", ErrCouponExpired, coupon.ID)
	}

	var existing int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM promo_grants
		WHERE tenant_id=$1 AND user_id=$2 AND campaign_id=$3`,
		coupon.TenantID, userID, campaign.ID).Scan(&existing); err != nil {
		return Grant{}, fmt.Errorf("promo: count coupon campaign %s grants: %w", campaign.ID, err)
	}
	if existing >= campaign.PerUserLimit {
		return Grant{}, fmt.Errorf("%w: campaign %s", ErrUserLimitReached, campaign.ID)
	}

	rules, err := parseRules(campaign.Type, campaign.Rules)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
	}
	reward, err := rewardMinor(0, rules)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
	}
	required, err := wageringRequired(reward, rules)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
	}

	var redeemedAt time.Time
	if err := tx.QueryRow(ctx, `
		UPDATE promo_coupons
		SET user_id=$2,status=2,redeemed_at=clock_timestamp()
		WHERE id=$1 AND tenant_id=$3 AND status=1 AND (user_id IS NULL OR user_id=$2)
		RETURNING redeemed_at`, coupon.ID, userID, coupon.TenantID).Scan(&redeemedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Grant{}, fmt.Errorf("%w: coupon %s", ErrCouponAlreadyRedeemed, coupon.ID)
		}
		return Grant{}, fmt.Errorf("promo: redeem coupon %s: %w", coupon.ID, err)
	}
	redeemedAt = redeemedAt.UTC()
	expireAt, err := depositGrantExpiry(redeemedAt, rules.Constraint.ExpireSeconds)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaign.ID, err)
	}
	grant := Grant{
		ID:             ulid.Make().String(),
		TenantID:       coupon.TenantID,
		UserID:         userID,
		CampaignID:     campaign.ID,
		CouponID:       &coupon.ID,
		RewardMinor:    reward,
		Currency:       campaign.Currency,
		Status:         GrantStatusPending,
		IdempotencyKey: "promo:coupon:" + coupon.ID + ":" + campaign.ID,
		ExpireAt:       expireAt,
	}
	grant.JournalNo = "promo-grant:" + grant.ID
	if _, err := tx.Exec(ctx, `
		INSERT INTO promo_grants
			(id,tenant_id,user_id,campaign_id,coupon_id,reward_minor,currency,status,idempotency_key,journal_no,expire_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		grant.ID, grant.TenantID, grant.UserID, grant.CampaignID, grant.CouponID,
		grant.RewardMinor, grant.Currency, grant.Status, grant.IdempotencyKey,
		grant.JournalNo, grant.ExpireAt); err != nil {
		return Grant{}, fmt.Errorf("promo: create grant for coupon %s: %w", coupon.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO promo_wagering (grant_id,required_minor,status) VALUES ($1,$2,1)`, grant.ID, required); err != nil {
		return Grant{}, fmt.Errorf("promo: create wagering for coupon grant %s: %w", grant.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Grant{}, fmt.Errorf("promo: commit coupon redemption: %w", err)
	}
	return grant, nil
}

func loadCoupon(ctx context.Context, q pgxRowQuerier, tenantID, code string) (couponSnapshot, error) {
	coupon, err := scanCoupon(q.QueryRow(ctx, `
		SELECT c.id,c.tenant_id,c.campaign_id,c.user_id,c.status,c.expire_at,
			p.id,p.type,p.status,p.rules,p.per_user_limit,p.currency,p.start_at,p.end_at,now()
		FROM promo_coupons c JOIN promo_campaigns p ON p.id=c.campaign_id AND p.tenant_id=c.tenant_id
		WHERE c.tenant_id=$1 AND c.code=$2`, tenantID, code))
	if errors.Is(err, pgx.ErrNoRows) {
		return couponSnapshot{}, fmt.Errorf("%w: code %s in tenant %s", ErrCouponNotFound, code, tenantID)
	}
	if err != nil {
		return couponSnapshot{}, fmt.Errorf("promo: load coupon %s: %w", code, err)
	}
	return coupon, nil
}

func loadCouponForUpdate(ctx context.Context, tx pgx.Tx, tenantID, couponID string) (couponSnapshot, error) {
	coupon, err := scanCoupon(tx.QueryRow(ctx, `
		SELECT c.id,c.tenant_id,c.campaign_id,c.user_id,c.status,c.expire_at,
			p.id,p.type,p.status,p.rules,p.per_user_limit,p.currency,p.start_at,p.end_at,clock_timestamp()
		FROM promo_coupons c JOIN promo_campaigns p ON p.id=c.campaign_id AND p.tenant_id=c.tenant_id
		WHERE c.tenant_id=$1 AND c.id=$2 FOR UPDATE OF c`, tenantID, couponID))
	if errors.Is(err, pgx.ErrNoRows) {
		return couponSnapshot{}, fmt.Errorf("%w: coupon %s", ErrCouponNotFound, couponID)
	}
	if err != nil {
		return couponSnapshot{}, fmt.Errorf("promo: load coupon %s for update: %w", couponID, err)
	}
	return coupon, nil
}

type pgxRowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func scanCoupon(row pgx.Row) (couponSnapshot, error) {
	var coupon couponSnapshot
	if err := row.Scan(&coupon.ID, &coupon.TenantID, &coupon.CampaignID, &coupon.UserID,
		&coupon.Status, &coupon.ExpireAt, &coupon.Campaign.ID, &coupon.Campaign.Type,
		&coupon.Campaign.Status, &coupon.Campaign.Rules, &coupon.Campaign.PerUserLimit,
		&coupon.Campaign.Currency, &coupon.Campaign.StartAt, &coupon.Campaign.EndAt,
		&coupon.Now); err != nil {
		return couponSnapshot{}, err
	}
	coupon.ExpireAt = coupon.ExpireAt.UTC()
	coupon.Campaign.StartAt = coupon.Campaign.StartAt.UTC()
	coupon.Campaign.EndAt = coupon.Campaign.EndAt.UTC()
	coupon.Now = coupon.Now.UTC()
	return coupon, nil
}

func loadPendingCouponGrant(ctx context.Context, q pgxRowQuerier, coupon couponSnapshot, userID string) (Grant, error) {
	if coupon.UserID != nil && *coupon.UserID != userID {
		return Grant{}, fmt.Errorf("%w: coupon %s belongs to another user", ErrCouponNotAssigned, coupon.ID)
	}
	grant, err := scanGrant(q.QueryRow(ctx, `
		SELECT id,tenant_id,user_id,campaign_id,coupon_id,reward_minor,currency,status,
			idempotency_key,journal_no,expire_at,issued_at
		FROM promo_grants WHERE tenant_id=$1 AND coupon_id=$2`,
		coupon.TenantID, coupon.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, fmt.Errorf("%w: coupon %s has no grant", ErrCouponAlreadyRedeemed, coupon.ID)
	}
	if err != nil {
		return Grant{}, fmt.Errorf("promo: load coupon %s grant: %w", coupon.ID, err)
	}
	if grant.UserID != userID {
		return Grant{}, fmt.Errorf("%w: coupon %s grant belongs to another user", ErrCouponNotAssigned, coupon.ID)
	}
	if grant.Status != GrantStatusPending {
		return grant, fmt.Errorf("%w: coupon %s grant is %d", ErrCouponAlreadyRedeemed, coupon.ID, grant.Status)
	}
	return grant, nil
}
