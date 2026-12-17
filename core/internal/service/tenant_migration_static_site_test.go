package service_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const moveStaleAfter = time.Minute

// staticMove is an account with one addon domain, about to move.
type staticMove struct {
	db           *sql.DB
	account      uuid.UUID
	source, dest uuid.UUID
	site         *models.Domain
	backups      *fakeMigrationBackup
	push         *fakeMigrationNodePush
	svc          *service.TenantMigrationService
}

func newStaticMove(t *testing.T) *staticMove {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, account, source, dest, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	m := &staticMove{db: db, account: account, source: source, dest: dest, push: &fakeMigrationNodePush{}}
	m.site = &models.Domain{
		AccountID: account, Name: "move-" + uuid.NewString()[:8] + ".static.test", Type: models.DomainTypeAddon,
		Status: models.DomainStatusActive, DocumentRoot: "public_html/move",
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), m.site))
	backupID := uuid.New()
	insertMigrationBackupRow(t, db, backupID, account, source)
	m.backups = &fakeMigrationBackup{backup: &models.Backup{ID: backupID, TenantID: account, NodeID: source,
		RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess}}
	m.svc = service.NewTenantMigrationService(db, repo.NewBackupConfigRepo(db, schedulerTestKeyring()),
		m.backups, m.push, nil, service.NewEventDispatcher(), nil).WithHeartbeatStaleAfter(moveStaleAfter)
	return m
}

// turnOn gives the site a live version, or only turns the feature on.
func (m *staticMove) turnOn(t *testing.T, live *uuid.UUID) {
	t.Helper()
	site := &models.StaticSite{DomainID: m.site.ID, SPAMode: models.StaticSPAModeAuto, ActiveRelease: live}
	if live != nil {
		previous := m.site.DocumentRoot
		site.PreviousDocumentRoot, site.Confirmed = &previous, true
		_, err := m.db.Exec(`UPDATE domains SET document_root=$2 WHERE id=$1`, m.site.ID, models.StaticDocumentRoot(m.site.Name))
		require.NoError(t, err)
	}
	require.NoError(t, repo.NewStaticSiteRepo(m.db).Upsert(t.Context(), site))
}

func (m *staticMove) heartbeat(t *testing.T, node uuid.UUID, age time.Duration, capabilities ...string) {
	t.Helper()
	require.NoError(t, repo.NewNodeHealthRepo(m.db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: node, ReceivedAt: time.Now().UTC().Add(-age), Capabilities: capabilities,
	}))
}

func (m *staticMove) stored(t *testing.T) *models.Account {
	t.Helper()
	account, err := repo.NewAccountRepo(m.db).FindByID(t.Context(), m.account)
	require.NoError(t, err)
	require.NotNil(t, account)
	return account
}

func TestMoveNeedsADestinationThatServesStaticSites(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heartbeat func(t *testing.T, m *staticMove)
	}{
		{"never reported", func(*testing.T, *staticMove) {}},
		{"without the capability", func(t *testing.T, m *staticMove) { m.heartbeat(t, m.dest, 0, "other_v1") }},
		{"stale heartbeat", func(t *testing.T, m *staticMove) {
			m.heartbeat(t, m.dest, 2*moveStaleAfter, models.StaticSitesCapability)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newStaticMove(t)
			live := uuid.New()
			m.turnOn(t, &live)
			tc.heartbeat(t, m)
			migration, err := m.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
			require.ErrorIs(t, err, service.ErrNodeLacksStaticSites)
			require.Nil(t, migration)
			var rows int
			require.NoError(t, m.db.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id=$1`, m.account).Scan(&rows))
			assert.Zero(t, rows)
			assert.Empty(t, m.backups.backupCalls)
			assert.Empty(t, m.push.calls)
			account := m.stored(t)
			assert.Equal(t, models.StatusActive, account.Status)
			assert.Equal(t, m.source, *account.NodeID)
		})
	}
}

// Only a version that is served has to be served again. A site never
// deployed, and the site of a removed domain, are no reason to refuse.
func TestMoveIsNotBlockedWithoutALiveVersion(t *testing.T) {
	for _, tc := range []string{"never deployed", "removed domain"} {
		t.Run(tc, func(t *testing.T) {
			m := newStaticMove(t)
			if tc == "never deployed" {
				m.turnOn(t, nil)
			} else {
				live := uuid.New()
				m.turnOn(t, &live)
				_, err := m.db.Exec(`UPDATE domains SET status='deleted' WHERE id=$1`, m.site.ID)
				require.NoError(t, err)
			}
			migration, err := m.svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
			require.NoError(t, err)
			assert.Equal(t, models.AccountMigrationStatusSuccess, migration.Status)
		})
	}
}

// A job may start long after it was accepted.
func TestMoveChecksTheDestinationAgainBeforeSuspending(t *testing.T) {
	m := newStaticMove(t)
	live := uuid.New()
	m.turnOn(t, &live)
	m.heartbeat(t, m.dest, 0, models.StaticSitesCapability)
	migration, err := m.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
	require.NoError(t, err)
	m.heartbeat(t, m.dest, 0)
	migration, err = m.svc.Run(t.Context(), migration)
	require.ErrorIs(t, err, service.ErrNodeLacksStaticSites)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Empty(t, m.backups.backupCalls)
	assert.Equal(t, models.StatusActive, m.stored(t).Status)
}

// slowBackup changes the world while the copy is made.
type slowBackup struct {
	*fakeMigrationBackup
	during func()
}

func (b slowBackup) RunBackupForAccount(ctx context.Context, id uuid.UUID, class string) (*models.Backup, error) {
	b.during()
	return b.fakeMigrationBackup.RunBackupForAccount(ctx, id, class)
}

// The copy can take hours. A destination that stopped serving static sites
// meanwhile does not get the account, and the source serves it again.
func TestMoveChecksTheDestinationRightBeforeTheSwitch(t *testing.T) {
	m := newStaticMove(t)
	live := uuid.New()
	m.turnOn(t, &live)
	m.heartbeat(t, m.dest, 0, models.StaticSitesCapability)
	suspended := ""
	backups := slowBackup{m.backups, func() {
		suspended = m.stored(t).Status
		m.heartbeat(t, m.dest, 0)
	}}
	svc := service.NewTenantMigrationService(m.db, repo.NewBackupConfigRepo(m.db, schedulerTestKeyring()),
		backups, m.push, nil, service.NewEventDispatcher(), nil).WithHeartbeatStaleAfter(moveStaleAfter)
	migration, err := svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
	require.ErrorIs(t, err, service.ErrNodeLacksStaticSites)
	assert.Equal(t, models.StatusSuspended, suspended)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Equal(t, models.AccountMigrationPhaseMovingPanelPointer, migration.Phase)
	assert.Empty(t, m.push.calls, "nothing may reach the destination")
	assert.Empty(t, m.backups.restoreCalls)
	account := m.stored(t)
	assert.Equal(t, models.StatusActive, account.Status)
	assert.Equal(t, m.source, *account.NodeID)
}

func TestMoveNamesTheSameVersionOnTheNewNode(t *testing.T) {
	m := newStaticMove(t)
	live := uuid.New()
	m.turnOn(t, &live)
	m.heartbeat(t, m.dest, 0, models.StaticSitesCapability)
	dest, err := repo.NewNodeRepo(m.db).FindByID(t.Context(), m.dest)
	require.NoError(t, err)
	var (
		mu  sync.Mutex
		got []*agentv1.StaticSite
	)
	events := migrationPushEvents(t, m.db, func(_ context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
		mu.Lock()
		defer mu.Unlock()
		if d := req.GetDomain(); endpoint == dest.AgentURL && d.GetName() == m.site.Name {
			got = append(got, d.GetStaticSite())
		}
		return true
	})
	svc := service.NewTenantMigrationService(m.db, repo.NewBackupConfigRepo(m.db, schedulerTestKeyring()), m.backups,
		service.NewNodePushService(m.db, schedulerTestKeyring(), events), nil, events, nil).WithHeartbeatStaleAfter(moveStaleAfter)
	_, err = svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, got)
	for _, site := range got {
		require.Equal(t, live.String(), site.GetReleaseId())
		require.Equal(t, m.site.Name, site.GetSite())
	}
}
