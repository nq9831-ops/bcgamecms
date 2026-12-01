package gateway

import (
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/withdraw"
)

func (s *Server) handlePaymentChannels(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.deposit.ListChannels(r.Context(), identity.TenantID, r.URL.Query().Get("currency"))
	if err != nil {
		s.respondError(w, r, "list payment channels", err)
		return
	}
	// Collection channels appear only while the chain readiness gate is open for
	// this tenant; the decision is memoized per channel for the whole request.
	var readyCache map[string]bool
	channelReady := func(channelID string) bool {
		if readyCache == nil {
			readyCache = make(map[string]bool, len(s.chainRegistrations))
		}
		if ready, seen := readyCache[channelID]; seen {
			return ready
		}
		ready := s.chainIssuanceReady(r.Context(), identity.TenantID, channelID)
		readyCache[channelID] = ready
		return ready
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if s.isCollectionChannel(item) && !channelReady(item.ID) {
			continue
		}
		result = append(result, map[string]any{
			"id": item.ID, "code": item.Code, "name": item.Name, "type": item.Type,
			"method": depositMethodText(item.Type, item.Code), "currency": item.Currency, "status": item.Status,
			"min": wireMoney(item.MinMinor, item.Currency), "max": wireMoney(item.MaxMinor, item.Currency),
			"fee_bps": item.FeeBP, "eta_minutes": item.ETAMinutes,
			"fee_bp": item.FeeBP, "min_minor": item.MinMinor, "max_minor": item.MaxMinor,
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleWithdrawMethods(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.withdraw.ListWithdrawMethods(r.Context(), identity.TenantID, r.URL.Query().Get("currency"))
	if err != nil {
		s.respondError(w, r, "list withdraw methods", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "code": item.Code, "name": item.Name, "method": strings.ToUpper(item.Method),
			"currency": item.Currency, "min": wireMoney(item.MinMinor, item.Currency),
			"max": wireMoney(item.MaxMinor, item.Currency), "fee": wireMoney(int64(item.FeeMinor), item.Currency),
			"fee_bp": item.FeeBP, "eta_minutes": item.ETAMinutes, "status": item.Status,
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleListPayees(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.withdraw.ListPayees(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "list payees", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, payeeViews(items))
}

func (s *Server) handleCreatePayee(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	var payload struct {
		Name      string `json:"name"`
		AccountNo string `json:"account_no"`
		Method    string `json:"method"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	item, err := s.withdraw.CreatePayee(r.Context(), identity.TenantID, identity.UserID,
		payload.Name, payload.AccountNo, payload.Method)
	if err != nil {
		s.respondError(w, r, "create payee", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, payeeViews([]withdraw.Payee{item})[0])
}

func (s *Server) handleSubmitPayeeVerification(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	recordID, err := s.withdraw.SubmitPayeeVerification(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "submit payee verification", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{"verification_id": recordID, "status": 1})
}

func (s *Server) handleGetPayeeVerification(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	verification, err := s.withdraw.GetPayeeVerificationForUser(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if errors.Is(err, withdraw.ErrPayeeVerificationNotFound) {
		api.WriteData(w, r, http.StatusOK, map[string]any{"status": 0})
		return
	}
	if err != nil {
		s.respondError(w, r, "get payee verification", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id": verification.ID, "payee_id": verification.PayeeID, "status": verification.Status,
		"submitted_at": verification.SubmittedAt.UTC(), "reviewed_at": verification.ReviewedAt,
		"reviewer_id": verification.ReviewerID, "reject_code": verification.RejectCode,
	})
}

func (s *Server) handleDeletePayee(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	if err := s.withdraw.DeletePayee(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id")); err != nil {
		s.respondError(w, r, "delete payee", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]string{"status": "deleted"})
}

func depositMethodText(channelType, code string) string {
	value := strings.ToLower(channelType + " " + code)
	switch {
	case strings.Contains(value, "alipay"):
		return "ALIPAY"
	case strings.Contains(value, "wechat"):
		return "WECHAT"
	case strings.Contains(value, "usdt"), strings.Contains(value, "crypto"):
		return "USDT"
	default:
		return "BANK"
	}
}

func payeeViews(items []withdraw.Payee) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "name": item.NameMasked, "name_masked": item.NameMasked,
			"account_no": item.AccountMasked, "account_masked": item.AccountMasked,
			"method": item.Method, "verified": item.Verified, "created_at": item.CreatedAt.UTC(),
		})
	}
	return result
}
