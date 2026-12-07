//go:build integration

package testpostgres

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	storagepg "github.com/pidginhost/ph-panel/apps/webmail/internal/storage/postgres"
)

// OpenTestPool returns a pool against the URL in TEST_DATABASE_URL.
// Skip the test when that env var is empty so unit-only runs are fast.
func OpenTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL unset")
	}
	pool, err := storagepg.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}
