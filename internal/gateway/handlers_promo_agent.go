package gateway

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/api"
)

func (s *Server) handleListPromotions(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.promo.ListCampaigns(r.Context(), identity.TenantID, identity.UserID, time.Now().UTC())
	if err != nil {
		s.respondError(w, r, "list promotions", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "code": item.Code, "name": item.Name, "type": item.Type, "status": item.Status,
			"reward_minor": item.RewardMinor, "currency": item.Currency, "start_at": item.StartAt, "end_at": item.EndAt,
			"required_minor": item.RequiredMinor, "accrued_minor": item.AccruedMinor,
			"wagering_status": item.WageringStatus, "claimed": item.Claimed,
		})
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"promotions": result})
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
	item, err := s.agent.AgentSummary(r.Context(), identity.UserID, agentCurrency(r, s.cfg.DefaultCurrency))
	if err != nil {
		s.respondError(w, r, "agent summary", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"agent_code": item.AgentCode, "level": item.Level, "downline_count": item.DownlineCount,
		"turnover_minor": item.TurnoverMinor, "commission_minor": item.CommissionMinor, "currency": item.Currency,
	})
}

func (s *Server) handleAgentSubordinates(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.agent.ListDownlines(r.Context(), identity.UserID)
	if err != nil {
		s.respondError(w, r, "agent subordinates", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"user_id": item.UserID, "parent_user_id": item.ParentUserID, "depth": item.Depth, "bound_at": item.BoundAt,
		})
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"subordinates": result})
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
	items, err := s.agent.ListCommissionRecords(r.Context(), identity.UserID, now.AddDate(0, 0, -days), now.Add(time.Second))
	if err != nil {
		s.respondError(w, r, "agent commissions", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "agent_id": item.AgentID, "period": item.Period, "currency": item.Currency,
			"basis": item.Basis, "rate_bp": item.RateBP, "status": item.Status,
			"base_minor": item.BaseMinor, "amount_minor": item.AmountMinor, "journal_no": item.JournalNo,
		})
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"commissions": result})
}

func agentCurrency(r *http.Request, fallback string) string {
	if value := strings.TrimSpace(r.URL.Query().Get("currency")); value != "" {
		return value
	}
	return fallback
}
