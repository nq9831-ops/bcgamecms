package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/compliance"
	"bcgame/internal/deposit"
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
		progress, err := s.promo.WageringProgress(r.Context(), identity.TenantID, identity.UserID, wallet.Currency)
		if err != nil {
			s.respondError(w, r, "wallet wagering progress", err)
			return
		}
		items = append(items, map[string]any{
			"currency":                wallet.Currency,
			"scale":                   wallet.Scale,
			"available_minor":         wallet.Available,
			"frozen_minor":            wallet.Frozen,
			"pending_minor":           wallet.Pending,
			"bonus_locked_minor":      wallet.BonusLocked,
			"wagering_required_minor": progress.RequiredMinor,
			"wagering_accrued_minor":  progress.AccruedMinor,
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
	closed, err := s.collectionUnavailable(r.Context(), identity.TenantID, payload.ChannelID)
	if err != nil {
		s.respondError(w, r, "resolve deposit channel", err)
		return
	}
	if closed {
		api.WriteError(w, r, http.StatusServiceUnavailable, "CHAIN_COLLECTION_UNAVAILABLE", "On-chain collection is unavailable")
		return
	}
	if registration, registered := s.chainRegistrations[payload.ChannelID]; registered {
		// Readiness passed: the scanner and the settlement loop are proven live,
		// so the order is created together with its collection address binding.
		orderID, address, status, err := s.deposit.CreateChainDepositOrder(r.Context(), identity.TenantID, identity.UserID,
			payload.ChannelID, payload.Currency, payload.AmountMinor, idempotencyKey)
		if err != nil {
			s.respondError(w, r, "create chain deposit", err)
			return
		}
		// The response carries the order's true status. A same-key replay of an
		// already settled order must not re-present payment fields: they only
		// exist while the order is still open (1 待支付 / 2 支付中).
		statusText := statusText(depositStatusText, status)
		data := map[string]any{
			"order_id":     orderID,
			"status":       statusText,
			"status_text":  statusText,
			"amount_minor": payload.AmountMinor,
			"currency":     payload.Currency,
		}
		if status == 1 || status == 2 {
			data["chain"] = registration.Chain
			data["pay_address"] = address
			data["pay_amount_minor"] = payload.AmountMinor
		}
		api.WriteData(w, r, http.StatusCreated, data)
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

// The legacy collection code is reserved only to deny access when registration
// is missing. It never enables collection and is not a general crypto matcher.
const legacyCollectionCode = "usdt_trc20"

func (s *Server) isCollectionChannel(channel deposit.Channel) bool {
	// Channel IDs are global. A tenant/config mismatch must not send a
	// registered channel through the ordinary order path.
	_, registered := s.chainRegistrations[channel.ID]
	return registered || (channel.Type == "crypto" && (channel.ID == legacyCollectionCode || channel.Code == legacyCollectionCode))
}

// chainIssuanceReady reports whether the registered collection channel may
// issue addresses for this tenant. A database failure in the readiness check
// fails closed (not ready) and is logged; it never opens the gate optimistically.
func (s *Server) chainIssuanceReady(ctx context.Context, tenantID, channelID string) bool {
	if _, registered := s.chainRegistrations[channelID]; !registered {
		return false
	}
	ready, reason, err := s.deposit.ChainReady(ctx, tenantID, s.cfg.ChainReadyScanMaxAge, s.cfg.ChainReadySweepMaxAge)
	if err != nil {
		s.logger.Error("gateway: chain readiness check failed",
			"tenant_id", tenantID, "channel_id", channelID, "err", err)
		return false
	}
	if !ready {
		s.logger.Info("gateway: chain collection not ready",
			"tenant_id", tenantID, "channel_id", channelID, "reason", reason)
	}
	return ready
}

// collectionUnavailable closes the ordinary and issuance paths for a collection
// channel: an unregistered legacy-named channel stays closed (registration is
// what binds it to the chain stack), while a registered channel is open only
// while ChainReady proves a live scanner and settlement loop for this tenant.
func (s *Server) collectionUnavailable(ctx context.Context, tenantID, channelID string) (bool, error) {
	if _, registered := s.chainRegistrations[channelID]; registered {
		return !s.chainIssuanceReady(ctx, tenantID, channelID), nil
	}
	channels, err := s.deposit.ListChannels(ctx, tenantID, "")
	if err != nil {
		return false, err
	}
	for _, channel := range channels {
		if channel.ID == channelID {
			return s.isCollectionChannel(channel), nil
		}
	}
	return false, nil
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
	MethodID    string `json:"method_id"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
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
	if payload.PayeeID == "" || payload.MethodID == "" || payload.Currency == "" || payload.AmountMinor <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"payee_id, method_id and currency are required and amount_minor must be positive")
		return
	}
	if orderID, status, existingFee, found, err := s.withdraw.FindWithdrawalByIdempotencyKey(r.Context(), identity.TenantID, idempotencyKey,
		identity.UserID, payload.PayeeID, payload.MethodID, payload.Currency, payload.AmountMinor); err != nil {
		s.respondError(w, r, "find withdrawal", err)
		return
	} else if found {
		// 上次请求可能停在落单与冻结之间：重放同一键时补做冻结。
		if status == 1 {
			if err := s.withdraw.ResumeWithdrawalFreeze(r.Context(), s.ledger, identity.TenantID, orderID,
				identity.UserID, payload.Currency, payload.AmountMinor); err != nil {
				s.respondError(w, r, "resume withdrawal freeze", err)
				return
			}
		}
		statusText := withdrawalStatusText(status)
		api.WriteData(w, r, http.StatusCreated, map[string]any{
			"order_id": orderID, "status": statusText, "status_code": status, "status_text": statusText,
			"amount_minor": payload.AmountMinor, "fee_minor": existingFee, "currency": payload.Currency,
		})
		return
	}
	if _, err := s.withdraw.QuoteWithdrawalMethodForPayee(r.Context(), identity.TenantID, payload.MethodID,
		payload.PayeeID, payload.Currency, payload.AmountMinor); err != nil {
		s.respondError(w, r, "quote withdrawal method", err)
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
	orderID, feeMinor, err := s.withdraw.CreateWithdrawalOrderWithMethod(r.Context(), s.ledger, identity.TenantID, identity.UserID,
		payload.PayeeID, payload.MethodID, payload.Currency, payload.AmountMinor, idempotencyKey)
	if err != nil {
		s.respondError(w, r, "create withdrawal", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"order_id":     orderID,
		"status":       "PENDING",
		"status_text":  "PENDING",
		"amount_minor": payload.AmountMinor,
		"fee_minor":    feeMinor,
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
