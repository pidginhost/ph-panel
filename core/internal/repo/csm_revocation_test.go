package repo_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestCSMRepo_WritesWaitForRevocation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	r := repo.NewCSMRepo(db, testKeyring())

	for _, operation := range []string{"new finding", "repeated finding", "verdict"} {
		t.Run(operation, func(t *testing.T) {
			nodeID, cleanup := createTestNode(t, db)
			t.Cleanup(cleanup)
			newFinding := func() *models.CSMFinding {
				return &models.CSMFinding{NodeID: nodeID, RemoteFindingID: "probe", Check: "probe"}
			}
			wantFindings := 0
			if operation == "repeated finding" {
				inserted, err := r.UpsertFinding(t.Context(), newFinding())
				require.NoError(t, err)
				require.True(t, inserted)
				wantFindings = 1
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() {
				if err := tx.Rollback(); !errors.Is(err, sql.ErrTxDone) {
					assert.NoError(t, err)
				}
			}()
			require.NoError(t, repo.NewNodeRepo(tx).Revoke(ctx, nodeID, time.Now()))
			var pid int
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))

			done := make(chan error, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				if operation == "verdict" {
					done <- r.InsertVerdict(ctx, &models.CSMVerdict{
						NodeID: nodeID, IP: "203.0.113.7", Reason: "probe", Verdict: "block",
					})
					return
				}
				_, err := r.UpsertFinding(ctx, newFinding())
				done <- err
			}()
			t.Cleanup(func() {
				cancel()
				<-finished
			})
			require.Eventually(t, func() bool {
				var blocked bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond, "the write must wait for revocation to commit")
			require.NoError(t, tx.Commit())
			require.ErrorIs(t, <-done, repo.ErrCSMSecretsNotFound)

			var findings, occurrences, verdicts int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(occurrences), 0)
				FROM csm_findings WHERE node_id = $1`, nodeID).Scan(&findings, &occurrences))
			assert.Equal(t, wantFindings, findings)
			assert.Equal(t, wantFindings, occurrences)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM csm_verdicts WHERE node_id = $1`, nodeID).Scan(&verdicts))
			assert.Zero(t, verdicts)
		})
	}
}
