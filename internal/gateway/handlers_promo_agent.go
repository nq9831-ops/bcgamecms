package gateway

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/api"
)

func (s *Server) handleListPromotions(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	// A self-excluded player must receive no marketing or campaign listing at
	// all, even though claiming is already blocked at the store level.
	if s.responsible != nil {
		blocked, err := s.responsible.MarketingBlocked(r.Context(), identity.TenantID, identity.UserID)
		if err != nil {
			s.respondError(w, r, "list promotions", err)
			return
		}
		if blocked {
			api.WriteData(w, r, http.StatusOK, make([]map[string]any, 0))
			return
		}
	}
	items, err := s.promo.ListCampaigns(r.Context(), identity.TenantID, identity.UserID, time.Now().UTC())
	if err != nil {
		s.respondError(w, r, "list promotions", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		progress := int64(0)
		if item.RequiredMinor > 0 {
			progress = item.AccruedMinor * 100 / item.RequiredMinor
			if progress > 100 {
				progress = 100
			}
		}
		endsAt := time.Time{}
		if item.EndAt != nil {
			endsAt = item.EndAt.UTC()
		}
		wageringStatus := "active"
		if item.WageringStatus == 2 {
			wageringStatus = "completed"
		}
		description, tag := "", "PROMO"
		if item.Description != nil && *item.Description != "" {
			description = *item.Description
		}
		if item.Tag != nil && *item.Tag != "" {
			tag = *item.Tag
		}
		result = append(result, map[string]any{
			"id": item.ID, "title": item.Name, "description": description, "tag": tag,
			"reward": wireMoney(item.RewardMinor, item.Currency), "ends_at": endsAt,
			"claimed": item.Claimed, "progress": progress,
			"required_minor": item.RequiredMinor, "accrued_minor": item.AccruedMinor, "wagering_status": wageringStatus,
			"code": item.Code, "name": item.Name, "type": item.Type, "status": item.Status,
			"reward_minor": item.RewardMinor, "currency": item.Currency, "start_at": item.StartAt, "end_at": item.EndAt,
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleClaimPromotion(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	grant, err := s.promo.ClaimCampaign(r.Context(), s.ledger, identity.TenantID, identity.UserID,
		r.PathValue("id"), time.Now().UTC())
	if err != nil {
		s.respondError(w, r, "claim promotion", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"grant_id": grant.ID, "reward_minor": grant.RewardMinor, "currency": grant.Currency, "status": grant.Status,
	})
}

func (s *Server) handleAgentSummary(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	period, ok := gatewayMonth(r, w)
	if !ok {
		return
	}
	item, err := s.agent.AgentSummaryForMonthForTenant(r.Context(), identity.TenantID, identity.UserID, agentCurrency(r, s.cfg.DefaultCurrency), period)
	if err != nil {
		s.respondError(w, r, "agent summary", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"code": item.AgentCode, "level": item.Level, "downline_count": item.DownlineCount,
		"commission":       wireMoney(item.CommissionMinor, item.Currency),
		"month_bet":        wireMoney(item.MonthBetMinor, item.Currency),
		"month_commission": wireMoney(item.MonthCommissionMinor, item.Currency),
		"period":           period,
		"agent_code":       item.AgentCode, "turnover_minor": item.TurnoverMinor,
		"commission_minor": item.CommissionMinor, "currency": item.Currency,
	})
}

func (s *Server) handleAgentSubordinates(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	period, ok := gatewayMonth(r, w)
	if !ok {
		return
	}
	currency := agentCurrency(r, s.cfg.DefaultCurrency)
	items, err := s.agent.ListDownlinesForMonthForTenant(r.Context(), identity.TenantID, identity.UserID, currency, period)
	if err != nil {
		s.respondError(w, r, "agent subordinates", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		nickname := item.UserID
		if user, err := s.users.Get(r.Context(), item.UserID); err == nil {
			nickname = user.Username
		} else if !errors.Is(err, errNotFound) {
			s.respondError(w, r, "downline nickname", err)
			return
		}
		result = append(result, map[string]any{
			"id": item.UserID, "nickname": nickname, "level": item.Depth, "joined_at": item.BoundAt.UTC(),
			"month_bet":        wireMoney(item.MonthBetMinor, currency),
			"month_commission": wireMoney(item.MonthCommissionMinor, currency),
			"user_id":          item.UserID, "parent_user_id": item.ParentUserID, "depth": item.Depth, "bound_at": item.BoundAt.UTC(),
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleAgentCommissions(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	days := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 365 {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "days must be between 1 and 365")
			return
		}
		days = parsed
	}
	now := time.Now().UTC()
	items, err := s.agent.ListCommissionRecordsForTenant(r.Context(), identity.TenantID, identity.UserID, now.AddDate(0, 0, -days), now.Add(time.Second))
	if err != nil {
		s.respondError(w, r, "agent commissions", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"date": item.Period, "bet_count": 0,
			"bet": wireMoney(item.BaseMinor, item.Currency), "commission": wireMoney(item.AmountMinor, item.Currency),
			"id": item.ID, "agent_id": item.AgentID, "period": item.Period, "currency": item.Currency,
			"basis": item.Basis, "rate_bp": item.RateBP, "status": item.Status,
			"base_minor": item.BaseMinor, "amount_minor": item.AmountMinor, "journal_no": item.JournalNo,
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func agentCurrency(r *http.Request, fallback string) string {
	if value := strings.TrimSpace(r.URL.Query().Get("currency")); value != "" {
		return value
	}
	return fallback
}

func gatewayMonth(r *http.Request, w http.ResponseWriter) (string, bool) {
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	if period == "" {
		period = time.Now().UTC().Format("2006-01")
	}
	if _, err := time.Parse("2006-01", period); err != nil || len(period) != 7 {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "period must be YYYY-MM")
		return "", false
	}
	return period, true
}
