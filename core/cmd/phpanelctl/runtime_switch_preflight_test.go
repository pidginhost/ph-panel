package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Stop at TLS setup so accepted preflights cannot reach a real agent.
type runtimeSmokePKI struct {
	err   error
	loads int
}

func (p *runtimeSmokePKI) Load(context.Context, models.PKIMaterialKind) (*models.PKIMaterial, error) {
	p.loads++
	return nil, p.err
}

func (p *runtimeSmokePKI) Save(context.Context, *models.PKIMaterial) error {
	return p.err
}

func (*runtimeSmokePKI) LoadOrInsert(_ context.Context, _ models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	return generate()
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(t.Context()))
	return db
}

func TestRuntimeSwitchSmokePreflight(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	userID, nodeID, planID, accountID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	name := "runtime-smoke-" + uuid.NewString()
	_, err := db.ExecContext(t.Context(), `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'test-hash', 'owner')`, userID, name, name+"@test.invalid")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, userID)
		require.NoError(t, err)
	})
	_, err = db.ExecContext(t.Context(), `INSERT INTO nodes (id, name, hostname, ip_address, agent_url, bootstrapped_at)
		VALUES ($1, $2, $3, '127.0.0.1', 'https://127.0.0.1:1', now())`, nodeID, name, name+".test.invalid")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM nodes WHERE id=$1`, nodeID)
		require.NoError(t, err)
	})
	_, err = db.ExecContext(t.Context(), `INSERT INTO plans (id, created_by, name) VALUES ($1, $2, $3)`, planID, userID, name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM plans WHERE id=$1`, planID)
		require.NoError(t, err)
	})
	_, err = db.ExecContext(t.Context(), `INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, main_domain, home_dir, status, runtime_name, runtime_version)
		VALUES ($1, $2, $2, $3, $4, 'runtime-smoke.test.invalid', '/home/runtime-smoke', 'active', 'php', '8.5')`, accountID, userID, planID, nodeID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
		require.NoError(t, err)
	})

	accounts, health := repo.NewAccountRepo(db), repo.NewNodeHealthRepo(db)
	for _, tc := range []struct {
		name         string
		capabilities []string
		wantError    string
	}{
		{name: "uninstalled target", capabilities: []string{"runtime-php-8_5"}, wantError: "runtime php/8.4 is not installed on node "},
		{name: "uninstalled original", capabilities: []string{"runtime-php-8_4"}, wantError: "original runtime php/8.5 is not installed on node "},
		{name: "installed round trip", capabilities: []string{"runtime-php-8_4", "runtime-php-8_5"}},
		{name: "missing heartbeat"},
		{name: "empty heartbeat", capabilities: []string{}},
		{name: "legacy capabilities", capabilities: []string{"waf"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, health.Delete(t.Context(), nodeID))
			if tc.capabilities != nil {
				require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: nodeID, Capabilities: tc.capabilities}))
			}
			account, err := accounts.FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.NotNil(t, account)
			account.RuntimeName, account.RuntimeVersion = "php", "8.5"
			require.NoError(t, accounts.Update(t.Context(), account))
			before, err := accounts.FindByID(t.Context(), accountID)
			require.NoError(t, err)

			tlsReached := errors.New("TLS setup reached")
			pki := &runtimeSmokePKI{err: tlsReached}
			caMgr, err := ca.LoadOrGenerate(t.Context(), pki)
			require.NoError(t, err)
			err = runRuntimeSwitchSmokeWithDeps(t.Context(), &cliDeps{db: db, cfg: &config.Config{}, ca: caMgr}, accountID, "php", "8.4")
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError+nodeID.String())
				require.Zero(t, pki.loads, "reject before setting up an agent connection")
			} else {
				require.ErrorIs(t, err, tlsReached, "accepted preflight must reach TLS setup")
				require.Equal(t, 1, pki.loads)
			}
			after, err := accounts.FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, before, after, "preflight must not change persisted account state")
		})
	}
}
