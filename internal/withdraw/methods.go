package withdraw

import (
	"context"
	"fmt"
)

// Method is a tenant-configured withdrawal product independent of payee accounts.
type Method struct {
	ID, Code, Name, Method, Currency string
	MinMinor, MaxMinor               int64
	FeeBP, FeeMinor, ETAMinutes      int
	Status                           int
}

// ListWithdrawMethods returns enabled products for a tenant and optional currency.
func (s *Store) ListWithdrawMethods(ctx context.Context, tenantID, currency string) ([]Method, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id,code,name,method,currency,min_minor,max_minor,fee_bp,fee_minor,eta_minutes,status
		FROM withdraw_methods
		WHERE tenant_id=$1 AND status=1 AND ($2='' OR currency=$2)
		ORDER BY code,id`, tenantID, currency)
	if err != nil {
		return nil, fmt.Errorf("withdraw: list methods: %w", err)
	}
	defer rows.Close()
	methods := make([]Method, 0)
	for rows.Next() {
		var method Method
		if err := rows.Scan(&method.ID, &method.Code, &method.Name, &method.Method, &method.Currency,
			&method.MinMinor, &method.MaxMinor, &method.FeeBP, &method.FeeMinor, &method.ETAMinutes, &method.Status); err != nil {
			return nil, fmt.Errorf("withdraw: scan method: %w", err)
		}
		methods = append(methods, method)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("withdraw: iterate methods: %w", err)
	}
	return methods, nil
}
