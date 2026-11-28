package withdraw

import (
	"context"
	"testing"
)

func TestSandboxAdapterSubmitsAndQueriesSucceeded(t *testing.T) {
	adapter := SandboxAdapter{}
	request := PayoutRequest{
		TenantID: "t1", WithdrawalID: "w-1", PayeeID: "payee-1", Currency: "CNY",
		AmountMinor: 980, IdempotencyKey: "withdraw-payout:w-1:1",
	}
	submitted, err := adapter.Submit(context.Background(), request)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if submitted.Status != PayoutSucceeded || submitted.Reference != "sandbox:withdraw-payout:w-1:1" {
		t.Fatalf("submit result = %+v", submitted)
	}
	queried, err := adapter.Query(context.Background(), request)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if queried != submitted {
		t.Fatalf("query result = %+v, want %+v", queried, submitted)
	}
	if err := validatePayoutResult(submitted); err != nil {
		t.Fatalf("sandbox result rejected by validation: %v", err)
	}
}
