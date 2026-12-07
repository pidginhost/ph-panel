package service_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBackupScheduler_RetentionFloorUsesNodePolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name    string
		days    int
		enabled bool
	}{
		{name: "default policy", days: 7, enabled: true},
		{name: "shorter policy", days: 2, enabled: true},
		{name: "disabled backups with longer policy", days: 9, enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sched, exec, db, accounts, cleanup := schedulerFixture(t, 4)
			t.Cleanup(cleanup)
			node := backupNodeForAccount(t, db, accounts[0])
			if tc.days != 7 {
				_, err := db.Exec(`UPDATE backup_configs SET retention_daily_days = $2, enabled = $3 WHERE node_id = $1`,
					node, tc.days, tc.enabled)
				require.NoError(t, err)
			}
			_, err := db.Exec(`UPDATE accounts SET status = 'suspended' WHERE id = $1`, accounts[1])
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, accounts[2])
			require.NoError(t, err)

			now := time.Now().UTC()
			sched.SetNowForTest(now)
			catalog := repo.NewBackupRepo(db)
			var want []uuid.UUID
			for accountIndex, account := range accounts {
				count := tc.days + 1
				if accountIndex == 3 {
					count = 1
				}
				for i := 0; i < count; i++ {
					// Every snapshot is expired by age, so only the floor can protect it.
					b := &models.Backup{
						TenantID: account, NodeID: node, Status: models.BackupStatusSuccess,
						ResticSnapshotID: uuid.NewString(), RetentionClass: models.BackupRetentionDaily,
						TakenAt: now.AddDate(0, 0, -100-i),
					}
					require.NoError(t, catalog.Insert(t.Context(), b))
					if accountIndex == 2 || i == tc.days {
						want = append(want, b.ID)
					}
				}
			}

			forgotten, errored := sched.RetentionSweepNow(t.Context())
			assert.Zero(t, errored)
			assert.Equal(t, len(want), forgotten)
			_, got := exec.snapshot()
			assert.ElementsMatch(t, want, got,
				"live tenants keep the node's count; deleted tenants expire by age")
		})
	}
}
