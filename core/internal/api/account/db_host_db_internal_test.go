package account

import (
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestTenantDBHostResolvesClusterVIP exercises the DB-backed path:
// account.db_cluster_id -> FindByID -> engine-matched VIP, against a real
// throwaway Postgres. The pure decision logic is covered by
// TestClusterTenantDBHost; this proves the cluster lookup + account pointer
// wiring end to end.
func TestTenantDBHostResolvesClusterVIP(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: %v", err)
	}

	clusters := repo.NewDbClusterRepo(db)
	cluster := &models.DbCluster{
		Name:         "phase-d-test-" + uuid.New().String()[:8],
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "dbvip.internal",
		WritePort:    5000,
		ReadPort:     5001,
		Status:       models.DbClusterStatusActive,
	}
	if err := clusters.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	h := &Handler{dbClusters: clusters}
	clustered := &models.Account{ID: uuid.New(), DbClusterID: &cluster.ID}

	if got := h.tenantDBHost(t.Context(), clustered, "postgresql"); got != "dbvip.internal:5000" {
		t.Fatalf("matching engine: got %q, want dbvip.internal:5000", got)
	}
	// Engine mismatch (mariadb db, postgresql cluster) must keep node-local.
	if got := h.tenantDBHost(t.Context(), clustered, "mariadb"); got != nodeLocalDBHost {
		t.Fatalf("engine mismatch: got %q, want %q", got, nodeLocalDBHost)
	}
	// No cluster pointer -> node-local.
	if got := h.tenantDBHost(t.Context(), &models.Account{ID: uuid.New()}, "mariadb"); got != nodeLocalDBHost {
		t.Fatalf("no cluster: got %q, want %q", got, nodeLocalDBHost)
	}
}
