// Package integration provides the live service check for CI test shards.
package integration

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

// RequireLiveServices checks the services used by the current shard. Other
// integration tests may skip when a developer runs them without services.
func RequireLiveServices(t *testing.T) {
	t.Helper()
	if os.Getenv("PHPANEL_INTEGRATION") == "" {
		t.Skip("PHPANEL_INTEGRATION not set; live services are optional outside the CI integration job")
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Fatal("PHPANEL_INTEGRATION is set but DATABASE_URL is empty")
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		t.Fatalf("postgres unreachable while PHPANEL_INTEGRATION is set: %v", err)
	}

	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		t.Fatal("PHPANEL_INTEGRATION is set but REDIS_URL is empty")
	}
	store, err := redis_store.Connect(redisURL)
	if err != nil {
		t.Fatalf("redis unreachable while PHPANEL_INTEGRATION is set: %v", err)
	}
	defer func() { _ = store.Close() }()
}
