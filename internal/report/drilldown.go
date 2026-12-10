package report

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Drilldown resolves a report cell to DWD detail using the same tenant, UTC day
// and currency filters as the report. Sensitive columns are redacted unless the
// caller carries reports.sensitive; the restriction is server-side, not a UI
// hint. Dimensions map to the DWD columns without ever interpolating user input
// into SQL identifiers.
func (s *W64Store) Drilldown(ctx context.Context, scope W64Scope, code, day, currency, dimension, dimensionID string) ([]W64DrilldownRow, error) {
	if scope.TenantID == "" || !scope.HasPermission("reports.view") {
		return nil, fmt.Errorf("report: w64 forbidden")
	}
	dayTime, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, fmt.Errorf("report: w64 invalid day %q", day)
	}
	start := dayTime.UTC()
	end := start.AddDate(0, 0, 1)
	reveal := scope.HasPermission("reports.sensitive")
	rows := make([]W64DrilldownRow, 0)

	orderArgs := []any{scope.TenantID, start, end, currency}
	orderWhere := "o.tenant_id=$1 AND o.occurred_at >= $2 AND o.occurred_at < $3 AND o.currency=$4"
	betArgs := []any{scope.TenantID, start, end, currency}
	betWhere := "b.tenant_id=$1 AND b.settled_at >= $2 AND b.settled_at < $3 AND b.currency=$4"
	if dimensionID != "" {
		switch dimension {
		case "user":
			orderArgs = append(orderArgs, dimensionID)
			orderWhere += fmt.Sprintf(" AND o.user_id=$%d", len(orderArgs))
			betArgs = append(betArgs, dimensionID)
			betWhere += fmt.Sprintf(" AND b.user_id=$%d", len(betArgs))
		case "game":
			betArgs = append(betArgs, dimensionID)
			betWhere += fmt.Sprintf(" AND b.game_id=$%d", len(betArgs))
		case "order":
			orderArgs = append(orderArgs, dimensionID)
			orderWhere += fmt.Sprintf(" AND o.order_id=$%d", len(orderArgs))
		case "bet":
			betArgs = append(betArgs, dimensionID)
			betWhere += fmt.Sprintf(" AND b.bet_id=$%d", len(betArgs))
		}
	}

	orderQuery := fmt.Sprintf(`
		SELECT o.order_id, o.user_id, o.kind, o.currency, o.amount_minor, o.status, o.occurred_at::text,
		       p.phone, p.id_no
		FROM %s o %s
		WHERE %s ORDER BY o.occurred_at, o.order_id`, s.tables.dwdOrders, s.piiJoin("o"), orderWhere)
	orderRows, err := s.pool.Query(ctx, orderQuery, orderArgs...)
	if err != nil {
		return nil, fmt.Errorf("report: w64 query order detail: %w", err)
	}
	for orderRows.Next() {
		var row W64DrilldownRow
		var phone, idNo *string
		if err := orderRows.Scan(&row.OrderID, &row.UserID, &row.Kind, &row.Currency,
			&row.AmountMinor, &row.Status, &row.OccurredAt, &phone, &idNo); err != nil {
			orderRows.Close()
			return nil, fmt.Errorf("report: w64 scan order detail: %w", err)
		}
		row.TenantID = scope.TenantID
		applySensitive(&row, phone, idNo, reveal)
		rows = append(rows, row)
	}
	if err := orderRows.Err(); err != nil {
		orderRows.Close()
		return nil, fmt.Errorf("report: w64 iterate order detail: %w", err)
	}
	orderRows.Close()

	betQuery := fmt.Sprintf(`
		SELECT b.bet_id, b.user_id, b.game_id, b.currency, b.stake_minor, b.status, b.placed_at::text,
		       p.phone, p.id_no
		FROM %s b %s
		WHERE %s ORDER BY b.placed_at, b.bet_id`, s.tables.dwdBets, s.piiJoin("b"), betWhere)
	betRows, err := s.pool.Query(ctx, betQuery, betArgs...)
	if err != nil {
		return nil, fmt.Errorf("report: w64 query bet detail: %w", err)
	}
	defer betRows.Close()
	for betRows.Next() {
		var row W64DrilldownRow
		var gameID string
		var phone, idNo *string
		if err := betRows.Scan(&row.BetID, &row.UserID, &gameID, &row.Currency,
			&row.AmountMinor, &row.Status, &row.OccurredAt, &phone, &idNo); err != nil {
			return nil, fmt.Errorf("report: w64 scan bet detail: %w", err)
		}
		row.TenantID = scope.TenantID
		row.Kind = "bet"
		applySensitive(&row, phone, idNo, reveal)
		rows = append(rows, row)
	}
	return rows, betRows.Err()
}

// piiJoin is built only from validated schema identifiers configured at wiring
// time; no request data ever reaches the join text.
func (s *W64Store) piiJoin(alias string) string {
	if s.cfg.PIISchema == "" {
		return fmt.Sprintf(`LEFT JOIN (SELECT ''::text AS tenant_id, ''::text AS user_id,
			NULL::text AS phone, NULL::text AS id_no WHERE false) p ON false`)
	}
	return fmt.Sprintf(`LEFT JOIN %s p ON p.tenant_id=%s.tenant_id AND p.user_id=%s.user_id`,
		s.tables.pii, alias, alias)
}

func applySensitive(row *W64DrilldownRow, phone, idNo *string, reveal bool) {
	if !reveal || phone == nil || strings.TrimSpace(*phone) == "" {
		row.Phone = nil
	} else {
		row.Phone = phone
	}
	if !reveal || idNo == nil || strings.TrimSpace(*idNo) == "" {
		row.IDNo = nil
	} else {
		row.IDNo = idNo
	}
}
