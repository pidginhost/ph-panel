package repo_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBackupRepo_RetentionFloorAcrossNodesAndClasses(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, accountStatus := range []string{"active", "suspended", "deleted"} {
		t.Run(accountStatus, func(t *testing.T) {
			db := openTestDB(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			nodeA, cleanupA := createTestNode(t, db)
			t.Cleanup(cleanupA)
			nodeB, cleanupB := createTestNode(t, db)
			t.Cleanup(cleanupB)
			tenant, cleanupTenant := seedBackupTestAccount(t, db, nodeB)
			t.Cleanup(cleanupTenant)
			other, cleanupOther := seedBackupTestAccount(t, db, nodeB)
			t.Cleanup(cleanupOther)
			_, err := db.Exec(`UPDATE accounts SET status = $2 WHERE id = $1`, tenant, accountStatus)
			require.NoError(t, err)

			r := repo.NewBackupRepo(db)
			now := time.Now().UTC()
			insert := func(accountID, nodeID uuid.UUID, class, status string, daysAgo int) uuid.UUID {
				t.Helper()
				b := &models.Backup{
					TenantID: accountID, NodeID: nodeID, RetentionClass: class, Status: status,
					ResticSnapshotID: uuid.NewString(), TakenAt: now.AddDate(0, 0, -daysAgo),
				}
				require.NoError(t, r.Insert(t.Context(), b))
				return b.ID
			}
			oldA := insert(tenant, nodeA, models.BackupRetentionDaily, models.BackupStatusSuccess, 240)
			oldB := insert(tenant, nodeB, models.BackupRetentionWeekly, models.BackupStatusSuccess, 230)
			held := insert(tenant, nodeB, models.BackupRetentionDaily, models.BackupStatusSuccess, 220)
			keptA := insert(tenant, nodeA, models.BackupRetentionMonthly, models.BackupStatusSuccess, 210)
			keptB := insert(tenant, nodeB, models.BackupRetentionWeekly, models.BackupStatusSuccess, 200)
			// Another tenant's newer snapshots must not displace this tenant's floor.
			insert(other, nodeB, models.BackupRetentionDaily, models.BackupStatusSuccess, 100)
			// Even a row with a snapshot ID cannot displace a successful restore point.
			for _, status := range []string{models.BackupStatusPending, models.BackupStatusRunning, models.BackupStatusFailed} {
				insert(tenant, nodeB, models.BackupRetentionDaily, status, 1)
			}
			_, err = db.Exec(`UPDATE backups SET retain_until = $2 WHERE id = $1`, held, now.AddDate(0, 0, 30))
			require.NoError(t, err)

			wantA, wantB := []uuid.UUID{oldA}, []uuid.UUID{oldB}
			wantGlobal := []uuid.UUID{oldA, oldB}
			if accountStatus == "deleted" {
				wantA = append(wantA, keptA)
				wantB = append(wantB, keptB)
				wantGlobal = append(wantGlobal, keptA, keptB)
			}
			daily, weekly, monthly := now.AddDate(0, 0, -7), now.AddDate(0, 0, -28), now.AddDate(0, 0, -90)
			for _, tc := range []struct {
				name string
				node uuid.UUID
				want []uuid.UUID
			}{
				{name: "previous node", node: nodeA, want: wantA},
				{name: "current node", node: nodeB, want: wantB},
				{name: "global", want: wantGlobal},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var expired []*models.Backup
					var err error
					if tc.node == uuid.Nil {
						expired, err = r.ListExpired(t.Context(), daily, weekly, monthly, 2)
					} else {
						expired, err = r.ListExpiredForNode(t.Context(), tc.node, daily, weekly, monthly, 2)
					}
					require.NoError(t, err)
					var got []uuid.UUID
					for _, b := range expired {
						// The global query also sees fixtures from other packages.
						if tc.node == uuid.Nil && b.TenantID != tenant && b.TenantID != other {
							continue
						}
						got = append(got, b.ID)
					}
					assert.Equal(t, tc.want, got, "only eligible snapshots may expire, in oldest-first order")
				})
			}
		})
	}
}

func TestBackupRepo_RetentionFloorBreaksTimestampTies(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	node, cleanupNode := createTestNode(t, db)
	t.Cleanup(cleanupNode)
	tenant, cleanupTenant := seedBackupTestAccount(t, db, node)
	t.Cleanup(cleanupTenant)
	r := repo.NewBackupRepo(db)
	now := time.Now().UTC()
	taken := now.AddDate(0, 0, -30)
	ids := make([]uuid.UUID, 2)
	for i := range ids {
		b := &models.Backup{
			TenantID: tenant, NodeID: node, Status: models.BackupStatusSuccess,
			ResticSnapshotID: uuid.NewString(), TakenAt: taken,
		}
		require.NoError(t, r.Insert(t.Context(), b))
		ids[i] = b.ID
	}
	if ids[0].String() > ids[1].String() {
		ids[0], ids[1] = ids[1], ids[0]
	}
	expired, err := r.ListExpiredForNode(t.Context(), node,
		now.AddDate(0, 0, -7), now.AddDate(0, 0, -28), now.AddDate(0, 0, -90), 1)
	require.NoError(t, err)
	require.Len(t, expired, 1, "equal timestamps must still preserve exactly one snapshot")
	assert.Equal(t, ids[0], expired[0].ID, "the higher ID wins a timestamp tie")
}
