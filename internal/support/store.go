package support

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"bcgame/internal/filestore"
)

var csStoreRuntime = struct {
	sync.RWMutex
	files map[*Store]filestore.Store
}{files: make(map[*Store]filestore.Store)}

// SetFileStore injects the W0 filestore. CS code never opens storage directly.
func (s *Store) SetFileStore(fs filestore.Store) {
	csStoreRuntime.Lock()
	defer csStoreRuntime.Unlock()
	if fs == nil {
		delete(csStoreRuntime.files, s)
		return
	}
	csStoreRuntime.files[s] = fs
}

func (s *Store) fileStore() filestore.Store {
	csStoreRuntime.RLock()
	defer csStoreRuntime.RUnlock()
	return csStoreRuntime.files[s]
}

// exec runs a single statement in its own transaction; databasePool intentionally
// exposes no Exec method, so all W60 writes go through this helper.
func (s *Store) exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.poolExec(ctx, sql, args...)
	return err
}

func (s *Store) poolExec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if pool, ok := s.pool.(interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}); ok {
		return pool.Exec(ctx, sql, args...)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}
