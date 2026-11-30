package gateway

import (
	"errors"
	"fmt"
	"testing"

	"bcgame/internal/compliance"
	"bcgame/internal/deposit"
	"bcgame/internal/game"
	"bcgame/internal/history"
	"bcgame/internal/ledger"
	"bcgame/internal/tablegame"
	"bcgame/internal/withdraw"
)

type opaqueSentinelError struct {
	sentinel error
}

func (e opaqueSentinelError) Error() string {
	return "opaque domain failure"
}

func (e opaqueSentinelError) Unwrap() error {
	return e.sentinel
}

func TestAPIErrorCharacterization(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantStatus  int
		wantCode    string
		wantMessage string
		wantNil     bool
	}{
		{
			name:        "wrapped compliance violation",
			err:         fmt.Errorf("check withdrawal compliance: %w", &compliance.Violation{Code: "KYC_REQUIRED", HTTPStatus: 422}),
			wantStatus:  422,
			wantCode:    "KYC_REQUIRED",
			wantMessage: "KYC_REQUIRED",
		},
		{
			name:        "wrapped bet not found",
			err:         fmt.Errorf("get bet: %w", game.ErrBetNotFound),
			wantStatus:  404,
			wantCode:    "NOT_FOUND",
			wantMessage: "not found",
		},
		{
			name:        "legacy channel not found text",
			err:         errors.New(`deposit: channel "bank_cn_01" not found`),
			wantStatus:  422,
			wantCode:    "CHANNEL_NOT_FOUND",
			wantMessage: "payment channel not found",
		},
		{
			name:        "wrapped deposit idempotency conflict",
			err:         fmt.Errorf("create deposit order: %w", deposit.ErrIdempotencyConflict),
			wantStatus:  409,
			wantCode:    "CONFLICT",
			wantMessage: "idempotency key was reused with a different deposit request",
		},
		{
			name:        "wrapped withdrawal idempotency conflict",
			err:         fmt.Errorf("create withdrawal order: %w", withdraw.ErrIdempotencyConflict),
			wantStatus:  409,
			wantCode:    "CONFLICT",
			wantMessage: "idempotency key was reused with a different withdrawal request",
		},
		{
			name:        "wrapped invalid bet cursor sentinel",
			err:         opaqueSentinelError{sentinel: game.ErrInvalidBetCursor},
			wantStatus:  400,
			wantCode:    "VALIDATION_FAILED",
			wantMessage: "invalid cursor",
		},
		{
			name:        "wrapped round not open sentinel",
			err:         opaqueSentinelError{sentinel: game.ErrRoundNotOpen},
			wantStatus:  422,
			wantCode:    "ROUND_NOT_OPEN",
			wantMessage: "round is not open for betting",
		},
		{
			name:        "wrapped game bet idempotency conflict sentinel",
			err:         opaqueSentinelError{sentinel: game.ErrBetIdempotencyConflict},
			wantStatus:  409,
			wantCode:    "CONFLICT",
			wantMessage: "idempotency key was reused with a different bet request",
		},
		{
			name:        "wrapped tablegame bet idempotency conflict sentinel",
			err:         opaqueSentinelError{sentinel: tablegame.ErrBetIdempotencyConflict},
			wantStatus:  409,
			wantCode:    "CONFLICT",
			wantMessage: "idempotency key was reused with a different bet request",
		},
		{
			name:        "wrapped unknown transaction type sentinel",
			err:         opaqueSentinelError{sentinel: history.ErrUnknownTransactionType},
			wantStatus:  400,
			wantCode:    "VALIDATION_FAILED",
			wantMessage: "invalid transaction type",
		},
		{
			name:        "wrapped callback order not found sentinel",
			err:         opaqueSentinelError{sentinel: deposit.ErrCallbackOrderNotFound},
			wantStatus:  422,
			wantCode:    "CALLBACK_REJECTED",
			wantMessage: "order not found",
		},
		{
			name:        "wrapped callback amount mismatch sentinel",
			err:         opaqueSentinelError{sentinel: deposit.ErrCallbackAmountMismatch},
			wantStatus:  422,
			wantCode:    "CALLBACK_REJECTED",
			wantMessage: "amount mismatch",
		},
		{
			name:        "unknown transaction type sentinel wins over invalid cursor text",
			err:         fmt.Errorf("lookup transaction (invalid cursor): %w", history.ErrUnknownTransactionType),
			wantStatus:  400,
			wantCode:    "VALIDATION_FAILED",
			wantMessage: "invalid transaction type",
		},
		{
			name:        "round not open sentinel wins over round not found text",
			err:         fmt.Errorf("round not found: %w", game.ErrRoundNotOpen),
			wantStatus:  422,
			wantCode:    "ROUND_NOT_OPEN",
			wantMessage: "round is not open for betting",
		},
		{
			name:        "deposit amount outside channel limits",
			err:         errors.New("deposit: amount is outside channel limits"),
			wantStatus:  422,
			wantCode:    "AMOUNT_OUT_OF_RANGE",
			wantMessage: "amount is outside channel limits",
		},
		{
			name:        "bet stake outside table limits",
			err:         errors.New("game: stake 5 outside table limits [100, 1000]"),
			wantStatus:  422,
			wantCode:    "STAKE_OUT_OF_RANGE",
			wantMessage: "stake is outside table limits",
		},
		{
			name:        "tablegame stake outside table limits",
			err:         errors.New("tablegame: stake 5 outside table limits [100,1000]"),
			wantStatus:  422,
			wantCode:    "STAKE_OUT_OF_RANGE",
			wantMessage: "stake is outside table limits",
		},
		{
			name:        "wrapped ledger idempotency conflict",
			err:         fmt.Errorf("freeze: %w", ledger.ErrIdempotencyConflict),
			wantStatus:  409,
			wantCode:    "CONFLICT",
			wantMessage: "idempotency key was reused with a different ledger request",
		},
		{
			name:    "unknown error",
			err:     errors.New(`unexpected database failure: relation "private_table" does not exist`),
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := apiError(tt.err)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("apiError() = %#v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("apiError() = nil, want mapped API error")
			}
			if got.Status != tt.wantStatus {
				t.Errorf("apiError().Status = %d, want %d", got.Status, tt.wantStatus)
			}
			if got.Code != tt.wantCode {
				t.Errorf("apiError().Code = %q, want %q", got.Code, tt.wantCode)
			}
			if got.Message != tt.wantMessage {
				t.Errorf("apiError().Message = %q, want %q", got.Message, tt.wantMessage)
			}
		})
	}
}
