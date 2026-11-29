package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"bcgame/internal/auth"
	"bcgame/internal/cryptox"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth"

type kycIndexMigrator interface {
	MigrateKYCIndexHashes(context.Context, int) (int, error)
}

func migrateAll(ctx context.Context, migrator kycIndexMigrator, batchSize int) (int, error) {
	if batchSize <= 0 {
		return 0, fmt.Errorf("kyc-migrate: batch size must be positive")
	}
	total := 0
	for {
		count, err := migrator.MigrateKYCIndexHashes(ctx, batchSize)
		if err != nil {
			return total, err
		}
		if count == 0 {
			return total, nil
		}
		if count < 0 || count > batchSize {
			return total, fmt.Errorf("kyc-migrate: invalid migrated count %d", count)
		}
		total += count
	}
}

func main() {
	batchSize := flag.Int("batch", 100, "records per migration transaction")
	flag.Parse()
	if *batchSize <= 0 {
		log.Fatal("kyc-migrate: batch must be positive")
	}
	key, err := auth.ParseKYCIndexKey(os.Getenv("KYC_INDEX_KEY"))
	if err != nil || len(key) == 0 {
		log.Fatal("kyc-migrate: KYC_INDEX_KEY is required")
	}
	keys, err := cryptox.NewFromEnv(cryptox.DefaultKeysEnv)
	if err != nil {
		log.Fatal("kyc-migrate: PII_ENCRYPTION_KEYS is required")
	}
	dsn := os.Getenv("AUTH_DATABASE_URL")
	if dsn == "" {
		dsn = defaultDSN
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatalf("kyc-migrate: connect: %v", err)
	}
	defer pool.Close()
	store := auth.NewStore(pool).WithKeyring(keys)
	svc := auth.NewServiceWithKeyring(store, keys).WithKYCIndexKey(key)
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := svc.EnsureKYCIndexKey(checkCtx); err != nil {
		log.Fatalf("kyc-migrate: verify index key: %v", err)
	}
	total, err := migrateAll(ctx, svc, *batchSize)
	if err != nil {
		log.Fatalf("kyc-migrate: %v", err)
	}
	log.Printf("kyc-migrate: migrated=%d", total)
}
