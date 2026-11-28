package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// MaxDepth is the maximum number of agent levels, including the root.
const MaxDepth = 5

// Bind attaches a new child agent to an active parent. Existing bindings are immutable.
func (s *Store) Bind(ctx context.Context, parentUserID, childUserID string) error {
	if parentUserID == "" || childUserID == "" {
		return errors.New("agent: parent and child user ids are required")
	}
	if parentUserID == childUserID {
		return errors.New("agent: self referral is not allowed")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("agent: begin bind: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, s.tenantID); err != nil {
		return fmt.Errorf("agent: lock hierarchy: %w", err)
	}

	var currentParent sql.NullString
	err = tx.QueryRow(ctx, `
		SELECT parent_id FROM agents WHERE tenant_id = $1 AND user_id = $2`,
		s.tenantID, childUserID).Scan(&currentParent)
	switch {
	case err == nil:
		if currentParent.Valid && currentParent.String == parentUserID {
			return tx.Commit(ctx)
		}
		return errors.New("agent: AGT_BIND_IMMUTABLE")
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("agent: find child binding: %w", err)
	}

	var status int16
	if err := tx.QueryRow(ctx, `
		SELECT status FROM agents WHERE tenant_id = $1 AND user_id = $2`,
		s.tenantID, parentUserID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("agent: parent agent not found")
		}
		return fmt.Errorf("agent: find parent agent: %w", err)
	}
	if status != 1 {
		return errors.New("agent: parent agent is not active")
	}
	if _, err := validateParentChain(ctx, tx, s.tenantID, parentUserID, childUserID); err != nil {
		return err
	}

	code := strings.ToUpper(ulid.Make().String()[16:])
	if _, err := tx.Exec(ctx, `
		INSERT INTO agents (tenant_id, user_id, parent_id, code, status)
		VALUES ($1, $2, $3, $4, 1)`,
		s.tenantID, childUserID, parentUserID, code); err != nil {
		return fmt.Errorf("agent: insert binding: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("agent: commit bind: %w", err)
	}
	return nil
}

func validateParentChain(ctx context.Context, tx pgx.Tx, tenantID, parentUserID, childUserID string) (int, error) {
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE chain(user_id, parent_id, depth, path) AS (
		  SELECT user_id, parent_id, 1, ARRAY[user_id]
		  FROM agents WHERE tenant_id = $1 AND user_id = $2
		  UNION ALL
		  SELECT a.user_id, a.parent_id, c.depth + 1, c.path || a.user_id
		  FROM agents a JOIN chain c ON a.tenant_id = $1 AND a.user_id = c.parent_id
		  WHERE NOT a.user_id = ANY(c.path)
		)
		SELECT user_id, parent_id, depth FROM chain`,
		tenantID, parentUserID)
	if err != nil {
		return 0, fmt.Errorf("agent: validate parent chain: %w", err)
	}
	defer rows.Close()

	seen := make(map[string]bool)
	maxDepth, count := 0, 0
	for rows.Next() {
		var userID string
		var parent sql.NullString
		var depth int
		if err := rows.Scan(&userID, &parent, &depth); err != nil {
			return 0, fmt.Errorf("agent: scan parent chain: %w", err)
		}
		count++
		if userID == childUserID || seen[userID] {
			return 0, errors.New("agent: hierarchy cycle is not allowed")
		}
		seen[userID] = true
		if parent.Valid && seen[parent.String] {
			return 0, errors.New("agent: hierarchy cycle is not allowed")
		}
		if depth >= MaxDepth {
			return 0, fmt.Errorf("agent: hierarchy depth exceeds %d", MaxDepth)
		}
		if depth > maxDepth {
			maxDepth = depth
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("agent: iterate parent chain: %w", err)
	}
	if count == 0 {
		return 0, errors.New("agent: parent agent not found")
	}
	return maxDepth + 1, nil
}
