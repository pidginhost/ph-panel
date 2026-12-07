package repo_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestRuntimeRepoListsFullAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	var nodeID uuid.UUID
	name := "runtime-full-" + uuid.NewString()[:8]
	err := db.QueryRowContext(t.Context(), `INSERT INTO nodes (name, hostname, ip_address, labels)
		VALUES ($1, 'runtime.example.com', '192.0.2.1', ARRAY['edge']) RETURNING id`, name).Scan(&nodeID)
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec(`DELETE FROM nodes WHERE id=$1`, nodeID)
		assert.NoError(t, err)
	}()
	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	_, err = db.ExecContext(t.Context(), `UPDATE accounts SET node_id=$2,
		runtime_name='php', runtime_version=$3, override_redis_max_memory_mb=64,
		spam_filter_mode='strict', spam_subject_prefix='[JUNK]',
		spam_allowlist=ARRAY['trusted@example.com'], spam_blocklist=ARRAY['blocked@example.com'],
		spam_score_threshold=8.5, php_ini_overrides='{"memory_limit":"128M"}',
		memory_used_mb=23, memory_limit_mb=128, redis_used_mb=17,
		status='suspended', suspension_reason='bandwidth' WHERE id=$1`, accountID, nodeID, name)
	require.NoError(t, err)
	stored, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, stored)

	runtimes := repo.NewRuntimeRepo(db)
	for _, scope := range []struct {
		name string
		list func(context.Context) ([]repo.RuntimeAccountUsage, error)
	}{
		{"all", func(ctx context.Context) ([]repo.RuntimeAccountUsage, error) {
			return runtimes.ListAccountsUsingRuntime(ctx, "php", name)
		}},
		{"outside scope", func(ctx context.Context) ([]repo.RuntimeAccountUsage, error) {
			return runtimes.ListAccountsUsingRuntimeOutsideScope(ctx, "php", name, []string{"other"})
		}},
	} {
		t.Run(scope.name, func(t *testing.T) {
			usages, err := scope.list(t.Context())
			require.NoError(t, err)
			require.Len(t, usages, 1)
			assert.Equal(t, *stored, usages[0].Account)
			assert.Equal(t, stored.UserID, usages[0].User.ID)
			assert.Equal(t, name, usages[0].NodeName)
			assert.Equal(t, []string{"edge"}, usages[0].Labels)
		})
	}
}

func TestRuntimeRepoCreatePersistsEmptyArrayDefaults(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	name := "phsmoke-" + uuid.NewString()[:8]
	runtimes := repo.NewRuntimeRepo(db)
	rt := &models.Runtime{
		Name:        name,
		Version:     "1",
		SocketType:  "none",
		HealthCheck: models.RuntimeHealthCheckSpec{Type: "none"},
	}
	t.Cleanup(func() {
		if rt.ID != uuid.Nil {
			_ = runtimes.Delete(t.Context(), rt.ID)
		}
	})

	if err := runtimes.Create(t.Context(), rt); err != nil {
		t.Fatalf("create runtime with nil args/scope: %v", err)
	}
	got, err := runtimes.FindByNameVersion(t.Context(), name, "1")
	if err != nil {
		t.Fatalf("find runtime: %v", err)
	}
	if got == nil {
		t.Fatal("expected runtime row")
	}
	if got.Args == nil || len(got.Args) != 0 {
		t.Fatalf("args = %#v, want empty non-nil slice", got.Args)
	}
	if got.Scope == nil || len(got.Scope) != 0 {
		t.Fatalf("scope = %#v, want empty non-nil slice", got.Scope)
	}
}

func TestRuntimeRepoUsageIncludesDomainPHPOverrides(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanupAccount := seedDomainRepoAccount(t, db)
	node := &models.Node{
		Name:        "runtime-domain-" + uuid.NewString()[:8],
		Hostname:    "runtime-domain.test.local",
		IPAddress:   "127.0.0.1",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://127.0.0.1:9090",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	runtimes := repo.NewRuntimeRepo(db)
	runtime := &models.Runtime{}
	defer func() {
		cleanupAccount()
		_, _ = db.Exec(`DELETE FROM nodes WHERE id=$1`, node.ID)
		if runtime.ID != uuid.Nil {
			_ = runtimes.Delete(t.Context(), runtime.ID)
		}
	}()
	_, err := db.Exec(`UPDATE nodes SET labels=ARRAY['general'] WHERE id=$1`, node.ID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, accountID, node.ID)
	require.NoError(t, err)

	version := "domain-" + uuid.NewString()[:8]
	runtime = &models.Runtime{
		Name:        "php",
		Version:     version,
		SocketType:  "none",
		HealthCheck: models.RuntimeHealthCheckSpec{Type: "none"},
		Scope:       []string{"legacy"},
	}
	require.NoError(t, runtimes.Create(t.Context(), runtime))
	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "runtime-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		PHPVersion:   version,
	}
	require.NoError(t, domains.Create(t.Context(), domain))

	count, err := runtimes.CountTenantsUsing(t.Context(), "php", version)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	count, err = runtimes.CountAccountsUsingRuntimeOutsideScope(t.Context(), "php", version, []string{"legacy"})
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	count, err = runtimes.CountNodeAccountsOutsideRuntimeScope(t.Context(), node.ID, []string{"general"})
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	require.NoError(t, domains.Delete(t.Context(), domain.ID))
	count, err = runtimes.CountTenantsUsing(t.Context(), "php", version)
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = runtimes.CountAccountsUsingRuntimeOutsideScope(t.Context(), "php", version, []string{"legacy"})
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = runtimes.CountNodeAccountsOutsideRuntimeScope(t.Context(), node.ID, []string{"general"})
	require.NoError(t, err)
	assert.Zero(t, count)
}
