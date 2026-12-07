package service_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type nodeMove struct{ from, to uuid.UUID }

func recordNodeMoves(events *service.EventDispatcher, accountID uuid.UUID) func() []nodeMove {
	var mu sync.Mutex
	var moves []nodeMove
	events.On(service.EventAccountNodeChanged, func(_ context.Context, e service.Event) {
		if e.AccountID != accountID || e.NodeID == nil || e.PreviousNodeID == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		moves = append(moves, nodeMove{from: *e.PreviousNodeID, to: *e.NodeID})
	})
	return func() []nodeMove {
		mu.Lock()
		defer mu.Unlock()
		return append([]nodeMove(nil), moves...)
	}
}

// A migration moves the account pointer to the destination node, which
// is the node change the DNS hooks repoint address records for.
func TestTenantMigrationService_EmitsNodeChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	events := service.NewEventDispatcher()
	moves := recordNodeMoves(events, accountID)
	var statusAtMove string
	events.On(service.EventAccountNodeChanged, func(ctx context.Context, e service.Event) {
		require.NoError(t, dbConn.QueryRowContext(ctx, `SELECT status FROM account_migrations WHERE account_id=$1`, e.AccountID).Scan(&statusAtMove))
	})
	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		&fakeMigrationBackup{backup: &models.Backup{
			ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
			RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess,
		}},
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	_, err := svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.NoError(t, err)
	require.Equal(t, []nodeMove{{from: sourceNodeID, to: destNodeID}}, moves())
	require.Equal(t, models.AccountMigrationStatusSuccess, statusAtMove, "DNS must not cut over before the destination restore succeeds")
}

// Reversing an IP substitution loses round-robin rows and captures records
// that already pointed at the destination. Failed migrations must leave DNS alone.
func TestTenantMigrationService_RollbackPreservesDNS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	events := service.NewEventDispatcher()
	moves := recordNodeMoves(events, accountID)
	records, zoneID := seedMigrationDNS(t, dbConn, events, accountID, sourceNodeID, destNodeID)
	before, err := records.ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		&fakeMigrationBackup{
			backup: &models.Backup{
				ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
				RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess,
			},
			restoreErr: errors.New("restore repo unavailable"),
		},
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	_, err = svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.Error(t, err)
	after, err := records.ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	require.ElementsMatch(t, before, after, "rollback must preserve record identities, content and metadata")
	require.Empty(t, moves(), "a failed migration must not publish a DNS cutover")
}

func seedMigrationDNS(t *testing.T, db *sql.DB, events *service.EventDispatcher, accountID, sourceID, destID uuid.UUID) (*repo.DnsRecordRepo, uuid.UUID) {
	t.Helper()
	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{AccountID: accountID, Name: "move-" + uuid.NewString()[:8] + ".example.com", Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id=$1`, domain.ID) })
	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{DomainID: domain.ID, Status: models.DnsZoneStatusActive, Serial: 1, Refresh: 3600, Retry: 900, Expire: 604800, MinimumTTL: 300}
	require.NoError(t, zones.Create(t.Context(), zone))
	nodes := repo.NewNodeRepo(db)
	source, err := nodes.FindByID(t.Context(), sourceID)
	require.NoError(t, err)
	dest, err := nodes.FindByID(t.Context(), destID)
	require.NoError(t, err)
	records := repo.NewDnsRecordRepo(db)
	for _, record := range []models.DnsRecord{
		{Type: "A", Name: "@", Content: source.IPAddress, TTL: 300},
		{Type: "A", Name: "@", Content: dest.IPAddress, TTL: 600},
		{Type: "A", Name: "www", Content: dest.IPAddress, TTL: 900},
	} {
		record.ZoneID = zone.ID
		require.NoError(t, records.Create(t.Context(), &record))
	}
	service.RegisterDNSHooks(events, zones, records, domains, nodes, repo.NewAccountRepo(db), service.NewZoneCreator(db))
	return records, zone.ID
}
