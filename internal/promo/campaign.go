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
	ErrAlreadyClaimed   = errors.New("promo: campaign already claimed")
	ErrCampaignExpired  = errors.New("promo: campaign expired")
	ErrCampaignInactive = errors.New("promo: campaign inactive")
	ErrCampaignNotFound = errors.New("promo: campaign not found")
)

// CampaignView is a campaign with the caller's latest reward progress.
type CampaignView struct {
	ID, Code, Name              string
	Description, Tag            *string
	Type, Status                int16
	RewardMinor                 int64
	Currency                    string
	StartAt, EndAt              *time.Time
	RequiredMinor, AccruedMinor int64
	WageringStatus              int16
	Claimed                     bool
}

// ListCampaigns returns campaigns that have not ended, including claim progress.
func (s *Store) ListCampaigns(ctx context.Context, tenantID, userID string, now time.Time) ([]CampaignView, error) {
	if tenantID == "" || userID == "" {
		return nil, fmt.Errorf("%w: tenant and user are required", ErrInvalidArgument)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.id,c.code,COALESCE(NULLIF(c.name,''),c.code),c.description,c.tag,c.type,c.status,
			CASE WHEN c.rules->'reward'->>'calc'='fixed'
				THEN COALESCE((c.rules->'reward'->>'fixed_minor')::bigint,0) ELSE 0 END,
			c.currency,c.start_at,c.end_at,
			COALESCE(g.required_minor,0),COALESCE(g.accrued_minor,0),COALESCE(g.status,0),
			(g.id IS NOT NULL)
		FROM promo_campaigns c
		LEFT JOIN LATERAL (
			SELECT g.id,w.required_minor,w.accrued_minor,w.status
			FROM promo_grants g JOIN promo_wagering w ON w.grant_id=g.id
			WHERE g.tenant_id=c.tenant_id AND g.campaign_id=c.id AND g.user_id=$2
			ORDER BY g.created_at DESC,g.id DESC LIMIT 1
		) g ON TRUE
		WHERE c.tenant_id=$1 AND c.status=$4 AND c.end_at>=$3
		ORDER BY c.start_at,c.id`, tenantID, userID, now, CampaignStatusActive)
	if err != nil {
		return nil, fmt.Errorf("promo: list campaigns: %w", err)
	}
	defer rows.Close()
	views := make([]CampaignView, 0)
	for rows.Next() {
		var view CampaignView
		if err := rows.Scan(&view.ID, &view.Code, &view.Name, &view.Description, &view.Tag, &view.Type, &view.Status,
			&view.RewardMinor, &view.Currency, &view.StartAt, &view.EndAt,
			&view.RequiredMinor, &view.AccruedMinor, &view.WageringStatus, &view.Claimed); err != nil {
			return nil, fmt.Errorf("promo: scan campaign view: %w", err)
		}
		if view.StartAt != nil {
			at := view.StartAt.UTC()
			view.StartAt = &at
		}
		if view.EndAt != nil {
			at := view.EndAt.UTC()
			view.EndAt = &at
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("promo: iterate campaigns: %w", err)
	}
	return views, nil
}

// ClaimCampaign records one fixed-reward claim and issues it through the shared grant Saga.
func (s *Store) ClaimCampaign(ctx context.Context, lg *ledger.Store, tenantID, userID, campaignID string, now time.Time) (Grant, error) {
	if tenantID == "" || userID == "" || campaignID == "" || lg == nil {
		return Grant{}, fmt.Errorf("%w: tenant, user, campaign and ledger are required", ErrInvalidArgument)
	}
	grant, err := s.prepareCampaignClaim(ctx, tenantID, userID, campaignID, now)
	if err != nil {
		return Grant{}, err
	}
	issued, err := s.issueGrant(ctx, lg, grant)
	if err != nil {
		if issued.ID == "" {
			issued = grant
		}
		return issued, fmt.Errorf("promo: issue campaign grant %s: %w", grant.ID, err)
	}
	return issued, nil
}

func (s *Store) prepareCampaignClaim(ctx context.Context, tenantID, userID, campaignID string, now time.Time) (Grant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: begin campaign claim: %w", err)
	}
	defer tx.Rollback(ctx)

	var campaign couponCampaign
	err = tx.QueryRow(ctx, `
		SELECT id,type,status,rules,per_user_limit,currency,start_at,end_at
		FROM promo_campaigns WHERE tenant_id=$1 AND id=$2 FOR UPDATE`,
		tenantID, campaignID).Scan(&campaign.ID, &campaign.Type, &campaign.Status,
		&campaign.Rules, &campaign.PerUserLimit, &campaign.Currency, &campaign.StartAt, &campaign.EndAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, fmt.Errorf("%w: %s", ErrCampaignNotFound, campaignID)
	}
	if err != nil {
		return Grant{}, fmt.Errorf("promo: lock campaign %s: %w", campaignID, err)
	}
	// A committed pending grant is the retry credential when ledger issuance
	// failed. Resume it before re-checking campaign eligibility so an expiry or
	// pause cannot strand an already-promised reward.
	var pendingGrantID string
	err = tx.QueryRow(ctx, `
		SELECT id FROM promo_grants
		WHERE tenant_id=$1 AND user_id=$2 AND campaign_id=$3 AND status=$4
		ORDER BY created_at,id LIMIT 1 FOR UPDATE`,
		tenantID, userID, campaignID, GrantStatusPending).Scan(&pendingGrantID)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return Grant{}, fmt.Errorf("promo: commit campaign retry %s: %w", campaignID, err)
		}
		return Grant{ID: pendingGrantID}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, fmt.Errorf("promo: load pending campaign grant %s: %w", campaignID, err)
	}
	// The policy runs only for a new claim. Resuming a committed pending grant
	// must stay available so an already-promised reward is not stranded by a
	// restriction added after the first attempt.
	if s.claimPolicy != nil {
		if err := s.claimPolicy.CheckPromotionClaim(ctx, tenantID, userID); err != nil {
			return Grant{}, err
		}
	}
	if campaign.Type == CampaignTypeCoupon || campaign.Status != CampaignStatusActive || campaign.StartAt.After(now) {
		return Grant{}, fmt.Errorf("%w: %s", ErrCampaignInactive, campaignID)
	}
	if !campaign.EndAt.After(now) {
		return Grant{}, fmt.Errorf("%w: %s", ErrCampaignExpired, campaignID)
	}
	rules, err := parseRules(campaign.Type, campaign.Rules)
	if err != nil || rules.Reward.Calc != "fixed" {
		return Grant{}, fmt.Errorf("%w: campaign %s requires a fixed reward", ErrCampaignInactive, campaignID)
	}
	reward, err := rewardMinor(0, rules)
	if err != nil {
		return Grant{}, fmt.Errorf("%w: campaign %s: %v", ErrCampaignInactive, campaignID, err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM promo_grants WHERE tenant_id=$1 AND user_id=$2 AND campaign_id=$3`,
		tenantID, userID, campaignID).Scan(&count); err != nil {
		return Grant{}, fmt.Errorf("promo: count campaign claims: %w", err)
	}
	if count >= campaign.PerUserLimit {
		return Grant{}, fmt.Errorf("%w: %s", ErrAlreadyClaimed, campaignID)
	}
	required, err := wageringRequired(reward, rules)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaignID, err)
	}
	expireAt, err := depositGrantExpiry(now, rules.Constraint.ExpireSeconds)
	if err != nil {
		return Grant{}, fmt.Errorf("promo: campaign %s: %w", campaignID, err)
	}
	grant := Grant{
		ID: ulid.Make().String(), TenantID: tenantID, UserID: userID, CampaignID: campaignID,
		RewardMinor: reward, Currency: campaign.Currency, Status: GrantStatusPending,
		IdempotencyKey: "promo:claim:" + campaignID + ":" + ulid.Make().String(),
		ExpireAt:       expireAt,
	}
	grant.JournalNo = "promo-grant:" + grant.ID
	if _, err := tx.Exec(ctx, `
		INSERT INTO promo_grants
			(id,tenant_id,user_id,campaign_id,reward_minor,currency,status,idempotency_key,journal_no,expire_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		grant.ID, grant.TenantID, grant.UserID, grant.CampaignID, grant.RewardMinor,
		grant.Currency, grant.Status, grant.IdempotencyKey, grant.JournalNo, grant.ExpireAt); err != nil {
		return Grant{}, fmt.Errorf("promo: create campaign grant: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO promo_wagering (grant_id,required_minor,status) VALUES ($1,$2,1)`, grant.ID, required); err != nil {
		return Grant{}, fmt.Errorf("promo: create campaign wagering: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Grant{}, fmt.Errorf("promo: commit campaign claim: %w", err)
	}
	return grant, nil
}

type WageringProgress struct {
	RequiredMinor int64
	AccruedMinor  int64
}

func (s *Store) WageringProgress(ctx context.Context, tenantID, userID, currency string) (WageringProgress, error) {
	if tenantID == "" || userID == "" || currency == "" {
		return WageringProgress{}, fmt.Errorf("%w: tenant, user and currency are required", ErrInvalidArgument)
	}
	var progress WageringProgress
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(w.required_minor),0), COALESCE(SUM(w.accrued_minor),0)
		FROM promo_wagering w JOIN promo_grants g ON g.id=w.grant_id
		WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.currency=$3 AND w.status IN (1,2)`,
		tenantID, userID, currency).Scan(&progress.RequiredMinor, &progress.AccruedMinor); err != nil {
		return WageringProgress{}, fmt.Errorf("promo: sum wagering progress: %w", err)
	}
	return progress, nil
}

// OutstandingWagering returns the remaining active wagering requirement in currency.
func (s *Store) OutstandingWagering(ctx context.Context, tenantID, userID, currency string) (int64, error) {
	if tenantID == "" || userID == "" || currency == "" {
		return 0, fmt.Errorf("%w: tenant, user and currency are required", ErrInvalidArgument)
	}
	var total int64
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(w.required_minor-w.accrued_minor),0)
		FROM promo_wagering w JOIN promo_grants g ON g.id=w.grant_id
		WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.currency=$3 AND w.status=1`,
		tenantID, userID, currency).Scan(&total); err != nil {
		return 0, fmt.Errorf("promo: sum outstanding wagering: %w", err)
	}
	return total, nil
}
