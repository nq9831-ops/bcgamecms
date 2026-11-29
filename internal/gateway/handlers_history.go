package gateway

import (
	"net/http"
	"strconv"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/history"
)

func (s *Server) handleWalletTransactions(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	rawWalletID := r.PathValue("id")
	var wallet Wallet
	var err error
	if rawWalletID == "wallet-cny" {
		wallet, err = s.wallets.GetByCurrency(r.Context(), identity.TenantID, identity.UserID, "CNY")
	} else if walletID, parseErr := strconv.ParseInt(rawWalletID, 10, 64); parseErr == nil && walletID > 0 {
		wallet, err = s.wallets.Get(r.Context(), identity.TenantID, identity.UserID, walletID)
	} else if strings.HasPrefix(rawWalletID, "wallet-") {
		err = errNotFound
	} else {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "invalid wallet id")
		return
	}
	if err != nil {
		s.respondError(w, r, "get wallet", err)
		return
	}
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return
	}
	txType := strings.ToLower(r.URL.Query().Get("type"))
	switch txType {
	case "", "deposit", "withdraw", "bet", "win", "bonus", "commission":
	default:
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "invalid transaction type")
		return
	}
	result, err := s.history.ListTransactions(r.Context(), identity.TenantID, identity.UserID,
		wallet.Currency, history.TxFilter{Type: txType, Cursor: page.Cursor, Limit: page.Limit})
	if err != nil {
		s.respondError(w, r, "list transactions", err)
		return
	}
	items := make([]map[string]any, 0, len(result.Items))
	for _, item := range result.Items {
		balanceAfter := int64(0)
		if item.BalanceAfter != nil {
			balanceAfter = *item.BalanceAfter
		} else {
			balanceAfter, err = s.wallets.BalanceAfter(r.Context(), identity.TenantID, identity.UserID,
				item.Currency, item.CreatedAt, item.ID)
			if err != nil {
				s.respondError(w, r, "transaction balance", err)
				return
			}
		}
		memo := item.Memo
		if memo == "" {
			memo = item.BizRef
		}
		if memo == "" {
			memo = item.JournalNo
		}
		items = append(items, map[string]any{
			"id": strconv.FormatInt(item.ID, 10), "type": wireTxType(item.Type), "direction": item.Direction,
			"journal_no": item.JournalNo, "biz_ref": item.BizRef, "currency": item.Currency,
			"amount": wireMoney(item.AmountMinor, item.Currency), "balance_after": wireMoney(balanceAfter, item.Currency),
			"amount_minor": item.AmountMinor, "status": "SUCCESS", "memo": memo, "raw_type": item.Type, "created_at": item.CreatedAt.UTC(),
		})
	}
	api.WritePage(w, r, items, result.NextCursor, result.HasMore)
}

func (s *Server) handleListDeposits(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	page, ok := historyPage(w, r)
	if !ok {
		return
	}
	status, ok := parseStatusQuery(w, r, depositStatusText, 7)
	if !ok {
		return
	}
	result, err := s.history.ListDepositOrders(r.Context(), identity.TenantID, identity.UserID,
		statusSlice(status), page.Cursor, page.Limit)
	if err != nil {
		s.respondError(w, r, "list deposits", err)
		return
	}
	api.WritePage(w, r, depositViews(result.Items), result.NextCursor, result.HasMore)
}

func (s *Server) handleGetDeposit(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	item, err := s.history.GetDepositOrder(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get deposit", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, depositViews([]history.DepositOrder{item})[0])
}

func (s *Server) handleListWithdrawals(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	page, ok := historyPage(w, r)
	if !ok {
		return
	}
	status, ok := parseStatusQuery(w, r, withdrawalStatusTextMap, 9)
	if !ok {
		return
	}
	result, err := s.history.ListWithdrawalOrders(r.Context(), identity.TenantID, identity.UserID,
		statusSlice(status), page.Cursor, page.Limit)
	if err != nil {
		s.respondError(w, r, "list withdrawals", err)
		return
	}
	api.WritePage(w, r, withdrawalViews(result.Items), result.NextCursor, result.HasMore)
}

func historyPage(w http.ResponseWriter, r *http.Request) (api.Page, bool) {
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return api.Page{}, false
	}
	return page, true
}

func statusSlice(status int16) []int16 {
	if status == 0 {
		return nil
	}
	return []int16{status}
}

var depositStatusText = map[int16]string{
	1: "PENDING", 2: "PAYING", 3: "PAID", 4: "SUCCESS", 5: "FAILED", 6: "CANCELLED", 7: "REVIEWING",
}

func depositViews(items []history.DepositOrder) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "order_id": item.ID, "channel_id": item.ChannelID, "currency": item.Currency,
			"amount_minor": item.AmountMinor, "credited_minor": item.CreditedMinor,
			"status": statusText(depositStatusText, item.Status), "status_code": item.Status,
			"status_text": statusText(depositStatusText, item.Status), "created_at": item.CreatedAt.UTC(),
		})
	}
	return result
}

func withdrawalViews(items []history.WithdrawalOrder) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "order_id": item.ID, "payee_id": item.PayeeID, "currency": item.Currency,
			"amount_minor": item.AmountMinor, "fee_minor": item.FeeMinor,
			"status": withdrawalStatusText(item.Status), "status_code": item.Status,
			"status_text": withdrawalStatusText(item.Status), "created_at": item.CreatedAt.UTC(),
		})
	}
	return result
}

func wireTxType(txType string) string {
	switch strings.ToLower(txType) {
	case "deposit", "withdraw", "bet", "win", "bonus", "commission":
		return strings.ToUpper(txType)
	default:
		return "BONUS"
	}
}
