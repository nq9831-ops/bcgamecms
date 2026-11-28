package gateway

import (
	"net/http"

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
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "code": item.Code, "name": item.Name, "type": item.Type,
			"currency": item.Currency, "status": item.Status, "fee_bp": item.FeeBP,
			"min_minor": item.MinMinor, "max_minor": item.MaxMinor,
		})
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"channels": result})
}

func (s *Server) handleWithdrawMethods(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.withdraw.ListPayees(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "list withdraw methods", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"withdraw_methods": payeeViews(items)})
}

func (s *Server) handleListPayees(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	items, err := s.withdraw.ListPayees(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "list payees", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"payees": payeeViews(items)})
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

func (s *Server) handleDeletePayee(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	if err := s.withdraw.DeletePayee(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id")); err != nil {
		s.respondError(w, r, "delete payee", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]string{"status": "deleted"})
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
