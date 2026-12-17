package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestStaticNodesRepositories(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	user, reseller := seedDNSOnlyTestUsers(t, db)
	node := createDNSOnlyTestNode(t, db, models.NodeTypeStatic)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck

	plans, nodes, accounts := repo.NewPlanRepo(tx), repo.NewNodeRepo(tx), repo.NewAccountRepo(tx)
	kind, err := nodes.PlanKind(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, models.KindHosting, kind)
	missing := uuid.New()
	_, err = nodes.PlanKind(ctx, &missing)
	require.ErrorIs(t, err, sql.ErrNoRows)

	p := &models.Plan{Name: uuid.NewString()}
	require.NoError(t, plans.Create(ctx, p))
	assert.Equal(t, models.KindHosting, string(p.Kind))
	p.Kind = models.KindStatic
	require.NoError(t, plans.Update(ctx, p))
	kind, err = nodes.PlanKind(ctx, &p.ID)
	require.NoError(t, err)
	assert.Equal(t, models.KindStatic, kind)
	p = &models.Plan{Name: uuid.NewString(), Kind: models.KindStatic}
	require.NoError(t, plans.Create(ctx, p))
	gotPlan, err := plans.FindByID(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, gotPlan)
	assert.Equal(t, models.KindStatic, string(gotPlan.Kind))

	a := &models.Account{UserID: user, ResellerID: reseller, PlanID: &p.ID, NodeID: &node, Kind: p.Kind,
		Status: models.StatusActive, MainDomain: uuid.NewString() + ".test"}
	require.NoError(t, accounts.Create(ctx, a))
	assert.Equal(t, "static", a.RuntimeName)
	assert.Empty(t, a.RuntimeVersion)
	got, err := accounts.FindByID(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.KindStatic, string(got.Kind))
	assert.Equal(t, "static", got.RuntimeName)
	assert.Empty(t, got.RuntimeVersion)
	n, err := nodes.FindByID(ctx, node)
	require.NoError(t, err)
	require.NotNil(t, n)
	assert.Equal(t, models.NodeTypeStatic, n.NodeType)
	n.NodeType = models.NodeTypeHosting
	require.ErrorIs(t, nodes.Update(ctx, n), repo.ErrNodeHasAccounts)
}

func TestStaticNodesAssignmentRacesConversion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	user, reseller := seedDNSOnlyTestUsers(t, db)
	for _, target := range []string{"node", "plan"} {
		for _, first := range []string{"convert", "assign"} {
			t.Run(target+"/"+first+"_first", func(t *testing.T) {
				node := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)
				p := &models.Plan{Name: uuid.NewString()}
				require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), p))
				t.Cleanup(func() {
					_, err := db.Exec("DELETE FROM accounts WHERE plan_id=$1", p.ID)
					require.NoError(t, err)
					_, err = db.Exec("DELETE FROM plans WHERE id=$1", p.ID)
					require.NoError(t, err)
				})
				convert := func(tx *sql.Tx) error {
					if target == "node" {
						_, err := tx.Exec("UPDATE nodes SET node_type='static' WHERE id=$1", node)
						return err
					}
					_, err := tx.Exec("UPDATE plans SET kind='static' WHERE id=$1", p.ID)
					return err
				}
				assign := func(tx *sql.Tx) error {
					_, err := tx.Exec("INSERT INTO accounts (user_id,reseller_id,node_id,plan_id) VALUES ($1,$2,$3,$4)", user, reseller, node, p.ID)
					return err
				}
				start, wait := convert, assign
				want := "accounts_" + target + "_kind"
				if first == "assign" {
					start, wait = assign, convert
					want = "nodes_type_accounts"
					if target == "plan" {
						want = "plans_kind_in_use"
					}
				}
				tx2, err := db.BeginTx(t.Context(), nil)
				require.NoError(t, err)
				defer tx2.Rollback() //nolint:errcheck
				tx1, err := db.BeginTx(t.Context(), nil)
				require.NoError(t, err)
				// Release the blocker before rolling back the waiter on failure.
				defer tx1.Rollback() //nolint:errcheck
				var pid int
				require.NoError(t, tx2.QueryRow("SELECT pg_backend_pid()").Scan(&pid))
				require.NoError(t, start(tx1))
				done := make(chan error, 1)
				go func() { done <- wait(tx2) }()
				waitForLockWait(t, db, pid)
				require.NoError(t, tx1.Commit())
				var pgErr *pq.Error
				require.ErrorAs(t, <-done, &pgErr)
				assert.Equal(t, want, pgErr.Constraint)
				switch want {
				case "accounts_plan_kind":
					require.ErrorIs(t, repo.AccountPlacementError(pgErr), models.ErrPlanKindMismatch)
				case "accounts_node_kind":
					require.ErrorIs(t, repo.AccountPlacementError(pgErr), models.ErrNodeKindMismatch)
				}
			})
		}
	}
}
