package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/compliance"
)

func (s *Server) handleWallets(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	wallets, err := s.wallets.List(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "wallets", err)
		return
	}
	items := make([]map[string]any, 0, len(wallets))
	for _, wallet := range wallets {
		items = append(items, map[string]any{
			"currency":           wallet.Currency,
			"scale":              wallet.Scale,
			"available_minor":    wallet.Available,
			"frozen_minor":       wallet.Frozen,
			"pending_minor":      wallet.Pending,
			"bonus_locked_minor": wallet.BonusLocked,
		})
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"wallets": items})
}

type createDepositPayload struct {
	ChannelID   string `json:"channel_id"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
}

func (s *Server) handleCreateDeposit(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
		return
	}
	var payload createDepositPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if payload.ChannelID == "" || payload.Currency == "" || payload.AmountMinor <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"channel_id, currency and positive amount_minor are required")
		return
	}
	orderID, err := s.deposit.CreateDepositOrder(r.Context(), identity.TenantID, identity.UserID,
		payload.ChannelID, payload.Currency, payload.AmountMinor, idempotencyKey)
	if err != nil {
		s.respondError(w, r, "create deposit", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"order_id":     orderID,
		"status":       "PENDING",
		"status_text":  "PENDING",
		"amount_minor": payload.AmountMinor,
		"currency":     payload.Currency,
	})
}

// callbackPayload is the channel-side notification body. The callback route is
// public, so every field is verified against the stored order inside
// deposit.ProcessCallback.
type callbackPayload struct {
	TenantID       string `json:"tenant_id"`
	ChannelID      string `json:"channel_id"`
	ChannelOrderID string `json:"channel_order_id"`
	OrderID        string `json:"order_id"`
	EventType      string `json:"event_type"`
	AmountMinor    int64  `json:"amount_minor"`
}

func (s *Server) handleDepositCallback(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err != nil {
		writeDecodeError(w, r, err)
		return
	}
	var payload callbackPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if payload.TenantID == "" || payload.ChannelID == "" || payload.OrderID == "" || payload.EventType == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"tenant_id, channel_id, order_id and event_type are required")
		return
	}
	if err := s.callbackVerifier.VerifyRequest(r, payload.ChannelID, body); err != nil {
		api.WriteError(w, r, http.StatusUnauthorized, "CALLBACK_SIGNATURE_INVALID", "invalid callback signature")
		return
	}
	err = s.deposit.ProcessCallback(r.Context(), s.ledger, payload.TenantID, payload.ChannelID,
		payload.ChannelOrderID, payload.OrderID, payload.EventType, payload.AmountMinor)
	if err != nil {
		s.respondError(w, r, "deposit callback", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

type createWithdrawalPayload struct {
	PayeeID     string `json:"payee_id"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
	FeeMinor    int64  `json:"fee_minor"`
	OTPCode     string `json:"otp_code"`
}

func (s *Server) handleCreateWithdrawal(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
		return
	}
	var payload createWithdrawalPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if payload.PayeeID == "" || payload.Currency == "" || payload.AmountMinor <= 0 || payload.FeeMinor < 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"payee_id and currency are required, amount_minor must be positive and fee_minor non-negative")
		return
	}
	if orderID, found, err := s.withdraw.FindWithdrawalByIdempotencyKey(r.Context(), identity.TenantID, idempotencyKey,
		identity.UserID, payload.PayeeID, payload.Currency, payload.AmountMinor, payload.FeeMinor); err != nil {
		s.respondError(w, r, "find withdrawal", err)
		return
	} else if found {
		api.WriteData(w, r, http.StatusCreated, map[string]any{
			"order_id": orderID, "status": "PENDING", "status_text": "PENDING",
			"amount_minor": payload.AmountMinor, "fee_minor": payload.FeeMinor, "currency": payload.Currency,
		})
		return
	}
	if err := s.compliance.Check(r.Context(), compliance.Request{
		TenantID: identity.TenantID, UserID: identity.UserID, Currency: payload.Currency,
		AmountMinor: payload.AmountMinor, IP: api.ClientIP(r), DeviceID: r.Header.Get("X-Device-Id"),
	}); err != nil {
		s.respondError(w, r, "withdrawal compliance", err)
		return
	}
	if s.cfg.WithdrawStepUpThresholdMinor == 0 || payload.AmountMinor >= s.cfg.WithdrawStepUpThresholdMinor {
		enabled, err := s.authStore.Get2FAStatus(r.Context(), identity.TenantID, identity.UserID)
		if err != nil {
			s.respondError(w, r, "withdrawal step-up status", err)
			return
		}
		if enabled {
			if err := s.auth.VerifyTOTPStepUp(r.Context(), identity.UserID, strings.TrimSpace(payload.OTPCode)); err != nil {
				s.respondError(w, r, "withdrawal step-up", err)
				return
			}
		}
	}
	orderID, err := s.withdraw.CreateWithdrawalOrder(r.Context(), s.ledger, identity.TenantID, identity.UserID,
		payload.PayeeID, payload.Currency, payload.AmountMinor, payload.FeeMinor, idempotencyKey)
	if err != nil {
		s.respondError(w, r, "create withdrawal", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"order_id":     orderID,
		"status":       "PENDING",
		"status_text":  "PENDING",
		"amount_minor": payload.AmountMinor,
		"fee_minor":    payload.FeeMinor,
		"currency":     payload.Currency,
	})
}

func (s *Server) handleGetWithdrawal(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	order, err := s.withdrawals.Get(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get withdrawal", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id":           order.ID,
		"order_id":     order.ID,
		"payee_id":     order.PayeeID,
		"status":       withdrawalStatusText(order.Status),
		"status_code":  order.Status,
		"status_text":  withdrawalStatusText(order.Status),
		"amount_minor": order.AmountMinor,
		"fee_minor":    order.FeeMinor,
		"currency":     order.Currency,
		"created_at":   order.CreatedAt.UTC(),
	})
}
