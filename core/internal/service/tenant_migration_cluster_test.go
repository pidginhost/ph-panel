package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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

// setTestFleet writes the fleet nameserver list (nil clears it) and
// restores the previous value when the test ends.
func setTestFleet(t *testing.T, db *sql.DB, nodes ...uuid.UUID) {
	t.Helper()
	var prev sql.NullString
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, service.FleetNameserversKey).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
		if prev.Valid {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, prev.String)
		}
	})
	writeTestFleet(t, db, nodes...)
}

func writeTestFleet(t *testing.T, db *sql.DB, nodes ...uuid.UUID) {
	t.Helper()
	if len(nodes) == 0 {
		_, err := db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
		require.NoError(t, err)
		return
	}
	entries := make([]service.FleetNameserver, len(nodes))
	for i, n := range nodes {
		entries[i] = service.FleetNameserver{Name: "ns" + string(rune('1'+i)) + ".example.com", NodeID: n}
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "entries": entries})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.FleetNameserversKey, string(raw))
	require.NoError(t, err)
}

// clusterPublisherPair adds two DNS nodes to act as active publishers.
func clusterPublisherPair(t *testing.T, db *sql.DB) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ids := [2]uuid.UUID{uuid.New(), uuid.New()}
	for i, id := range ids {
		_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, dns_enabled, status) VALUES ($1, $2, $2, $3, true, 'active')`,
			id, "guard-pub-"+id.String()[:8], []string{"198.51.100.91", "198.51.100.92"}[i])
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, id) })
	}
	return ids[0], ids[1]
}

type migrationGuardRun struct {
	db                      *sql.DB
	accountID, source, dest uuid.UUID
	backups                 *fakeMigrationBackup
	nodePush                *fakeMigrationNodePush
	tenantDeletes           []uuid.UUID
	svc                     *service.TenantMigrationService
	publisherA, publisherB  uuid.UUID
}

func newMigrationGuardRun(t *testing.T) *migrationGuardRun {
	t.Helper()
	db, accountID, source, dest, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	r := &migrationGuardRun{db: db, accountID: accountID, source: source, dest: dest, nodePush: &fakeMigrationNodePush{}}
	r.publisherA, r.publisherB = clusterPublisherPair(t, db)
	setTestFleet(t, db, r.publisherA)
	backupID := uuid.New()
	insertMigrationBackupRow(t, db, backupID, accountID, source)
	r.backups = &fakeMigrationBackup{backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: source,
		RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess}}
	events := service.NewEventDispatcher()
	events.On(service.EventTenantDeleted, func(_ context.Context, e service.Event) {
		if e.NodeID != nil {
			r.tenantDeletes = append(r.tenantDeletes, *e.NodeID)
		}
	})
	r.svc = service.NewTenantMigrationService(db, repo.NewBackupConfigRepo(db, schedulerTestKeyring()),
		r.backups, r.nodePush, service.NewAccountService(db, nil, events), events, nil)
	return r
}

func (r *migrationGuardRun) activate(t *testing.T) {
	writeTestFleet(t, r.db, r.publisherA, r.publisherB)
}

func (r *migrationGuardRun) accountNode(t *testing.T) uuid.UUID {
	t.Helper()
	var node uuid.UUID
	require.NoError(t, r.db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, r.accountID).Scan(&node))
	return node
}

// makeStatic turns the run into the move of a static account between two
// ready static nodes. An account cannot change kind, so it is added again.
func (r *migrationGuardRun) makeStatic(t *testing.T) {
	t.Helper()
	var user, reseller uuid.UUID
	var mainDomain, homeDir string
	require.NoError(t, r.db.QueryRow(`SELECT user_id, reseller_id, main_domain, home_dir FROM accounts WHERE id = $1`,
		r.accountID).Scan(&user, &reseller, &mainDomain, &homeDir))
	_, err := r.db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, r.accountID)
	require.NoError(t, err)
	_, err = r.db.Exec(`DELETE FROM accounts WHERE id = $1`, r.accountID)
	require.NoError(t, err)
	for _, node := range []uuid.UUID{r.source, r.dest} {
		_, err = r.db.Exec(`UPDATE nodes SET node_type = 'static' WHERE id = $1`, node)
		require.NoError(t, err)
		require.NoError(t, repo.NewNodeHealthRepo(r.db).Upsert(t.Context(), &models.NodeHealth{
			NodeID: node, ReceivedAt: time.Now().UTC(),
			Capabilities: []string{models.StaticSitesCapability, models.StaticProfileCapability},
		}))
	}
	_, err = r.db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $3, $4, $5, $6, 'active', 'static', 'static', '')`,
		r.accountID, user, reseller, r.source, mainDomain, homeDir)
	require.NoError(t, err)
	// A moved account would keep the fixture from deleting its destination,
	// and static rows left behind block the down migrations.
	t.Cleanup(func() {
		_, _ = r.db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, r.accountID)
		_, _ = r.db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, r.accountID)
		_, _ = r.db.Exec(`DELETE FROM accounts WHERE id = $1`, r.accountID)
		_, _ = r.db.Exec(`UPDATE nodes SET node_type = 'hosting' WHERE id IN ($1, $2)`, r.source, r.dest)
	})
	insertMigrationBackupRow(t, r.db, r.backups.backup.ID, r.accountID, r.source)
	r.svc.WithHeartbeatStaleAfter(moveStaleAfter)
}

// A static account has no zone for the cluster to follow, so it moves while
// the cluster is active, whether that began before or during the move.
func TestClusterGuardStaticMigrationRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for name, arrange := range map[string]func(*testing.T, *migrationGuardRun){
		"active before the start": func(t *testing.T, r *migrationGuardRun) { r.activate(t) },
		"activated during the restore": func(t *testing.T, r *migrationGuardRun) {
			r.backups.restoreHook = func(context.Context) error {
				r.activate(t)
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMigrationGuardRun(t)
			r.makeStatic(t)
			arrange(t, r)
			m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
			require.NoError(t, err)
			m, err = r.svc.Run(t.Context(), m)
			require.NoError(t, err)
			assert.Equal(t, models.AccountMigrationStatusSuccess, m.Status)
			assert.Equal(t, r.dest, r.accountNode(t))
			assert.Equal(t, []uuid.UUID{r.source}, r.tenantDeletes)
		})
	}
}

// The rollback of a static account without a zone is not held back by an
// active cluster: the destination is deleted and the source serves again.
func TestClusterGuardStaticMigrationRollsBack(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	r.makeStatic(t)
	restoreErr := errors.New("restore repo unavailable")
	r.backups.restoreHook = func(context.Context) error {
		r.activate(t)
		return restoreErr
	}
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.NoError(t, err)
	m, err = r.svc.Run(t.Context(), m)
	require.ErrorIs(t, err, restoreErr)
	assert.NotErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Equal(t, models.AccountMigrationStatusFailed, m.Status)
	assert.Equal(t, r.source, r.accountNode(t))
	var status string
	require.NoError(t, r.db.QueryRow(`SELECT status FROM accounts WHERE id = $1`, r.accountID).Scan(&status))
	assert.Equal(t, models.StatusActive, status)
	assert.Equal(t, []uuid.UUID{r.dest}, r.tenantDeletes)
}

// A zone of a removed domain may still be held by publishers.
func TestClusterGuardStaticAccountWithZoneRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, status := range []string{models.DomainStatusActive, models.DomainStatusDeleted} {
		t.Run(status+" domain", func(t *testing.T) {
			r := newMigrationGuardRun(t)
			r.makeStatic(t)
			domainID := uuid.New()
			_, err := r.db.Exec(`INSERT INTO domains (id, account_id, name, document_root, status) VALUES ($1, $2, $3, '/home/x/public_html', $4)`,
				domainID, r.accountID, "static-zone-"+uuid.NewString()[:8]+".example.com", status)
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = r.db.Exec(`DELETE FROM domains WHERE id = $1`, domainID) })
			_, err = r.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, domainID)
			require.NoError(t, err)
			r.activate(t)
			m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
			require.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
			assert.Nil(t, m)
			var n int
			require.NoError(t, r.db.QueryRow(`SELECT count(*) FROM account_migrations WHERE account_id = $1`, r.accountID).Scan(&n))
			assert.Zero(t, n, "no migration is recorded")
		})
	}
}

func TestClusterGuardMigrationStartRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	r.activate(t)
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Equal(t, service.ErrClusterMoveUnavailable.Error(), err.Error(), "the refusal reads as the sentinel")
	assert.Nil(t, m)
	var n int
	require.NoError(t, r.db.QueryRow(`SELECT count(*) FROM account_migrations WHERE account_id = $1`, r.accountID).Scan(&n))
	assert.Zero(t, n, "no migration is recorded")
}

func TestClusterGuardMigrationRunRefusedBeforePointerMove(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.NoError(t, err)
	r.activate(t) // a stage was created after the move started
	m, err = r.svc.Run(t.Context(), m)
	require.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Equal(t, models.AccountMigrationStatusFailed, m.Status)
	assert.Equal(t, r.source, r.accountNode(t), "the account stays on its source")
	assert.Empty(t, r.nodePush.calls, "the destination is not provisioned")
	assert.Empty(t, r.backups.restoreCalls)
	assert.Empty(t, r.tenantDeletes, "nothing is deleted on either node")
}

func TestClusterGuardMigrationRunRefusedBeforeSourceDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	r.backups.restoreHook = func(context.Context) error {
		r.activate(t)
		return nil
	}
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.NoError(t, err)
	m, err = r.svc.Run(t.Context(), m)
	require.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Equal(t, models.AccountMigrationStatusFailed, m.Status)
	assert.Empty(t, r.tenantDeletes, "neither the source nor a possibly serving destination is deleted")
}

type fakeDNSSEC struct {
	enabled map[string]bool
	err     error
	asked   []string
}

func (f *fakeDNSSEC) DNSSECStatus(_ context.Context, _ uuid.UUID, req *agentv1.DNSSECStatusRequest) (*agentv1.DNSSECStatusResponse, error) {
	f.asked = append(f.asked, req.Zone)
	if f.err != nil {
		return nil, f.err
	}
	return &agentv1.DNSSECStatusResponse{Success: true, Status: &agentv1.DNSSECZoneStatus{Zone: req.Zone, Enabled: f.enabled[req.Zone]}}, nil
}

func TestMigrationRefusesSignedZoneEvenStandalone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	_, err := r.db.Exec(`UPDATE nodes SET dns_enabled = true WHERE id = $1`, r.source)
	require.NoError(t, err)
	zone := "signed-" + uuid.NewString()[:8] + ".example.com"
	domainID := uuid.New()
	_, err = r.db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/x/public_html')`, domainID, r.accountID, zone)
	require.NoError(t, err)
	_, err = r.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, domainID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = r.db.Exec(`DELETE FROM domains WHERE id = $1`, domainID) })

	for name, c := range map[string]struct {
		reader *fakeDNSSEC
		want   error
	}{
		"signed": {&fakeDNSSEC{enabled: map[string]bool{zone: true}}, service.ErrSignedZoneMove},
		// A dead source is not reported as a signed zone.
		"status unknown": {&fakeDNSSEC{err: errors.New("agent unreachable")}, service.ErrDNSSECStatusUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			r.svc.WithDNSSEC(c.reader)
			m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
			require.ErrorIs(t, err, c.want)
			assert.Nil(t, m)
			assert.Equal(t, []string{zone}, c.reader.asked)
		})
	}
	t.Run("status unknown keeps its own reason", func(t *testing.T) {
		r.svc.WithDNSSEC(&fakeDNSSEC{err: errors.New("agent unreachable")})
		_, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
		require.Error(t, err)
		assert.NotErrorIs(t, err, service.ErrSignedZoneMove)
		assert.Contains(t, err.Error(), "cannot read DNSSEC status from the source node; bring it back or turn DNS off on it first")
	})
	t.Run("unsigned moves", func(t *testing.T) {
		r.svc.WithDNSSEC(&fakeDNSSEC{})
		m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
		require.NoError(t, err)
		_, _ = r.svc.Abandon(t.Context(), m, errors.New("test done"))
	})
	t.Run("signed after admission", func(t *testing.T) {
		reader := &fakeDNSSEC{enabled: map[string]bool{}}
		r.svc.WithDNSSEC(reader)
		m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
		require.NoError(t, err)
		reader.enabled[zone] = true
		_, err = r.svc.Run(t.Context(), m)
		require.ErrorIs(t, err, service.ErrSignedZoneMove)
		assert.Empty(t, r.nodePush.calls)
		assert.Empty(t, r.backups.restoreCalls)
		assert.Empty(t, r.tenantDeletes)
		assert.Equal(t, r.source, r.accountNode(t))
	})
}

// A stage that starts after the destination was provisioned also stops the
// rollback: the destination may serve the zones by then, so it is neither
// deleted nor handed back; both copies stay for the operator.
func TestClusterGuardMigrationRollbackKeepsProvisionedDestination(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	r.backups.restoreHook = func(context.Context) error {
		r.activate(t)
		return errors.New("restore repo unavailable")
	}
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.NoError(t, err)
	m, err = r.svc.Run(t.Context(), m)
	require.Error(t, err)
	assert.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Contains(t, err.Error(), "operator recovery")
	assert.Equal(t, models.AccountMigrationStatusFailed, m.Status)
	assert.Empty(t, r.tenantDeletes, "the provisioned destination is not deleted")
	assert.Equal(t, r.dest, r.accountNode(t), "the pointer is not moved back while clustered")
	var status string
	require.NoError(t, r.db.QueryRow(`SELECT status FROM accounts WHERE id = $1`, r.accountID).Scan(&status))
	assert.Equal(t, models.StatusSuspended, status, "the destination stays suspended")
}

// A zone confirmed during an earlier, canceled stage keeps its account on
// its node even when the fleet is standalone again.
func TestClusterGuardMigrationRefusesConfirmedZones(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	domainID := uuid.New()
	_, err := r.db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/x/public_html')`,
		domainID, r.accountID, "confirmed-"+uuid.NewString()[:8]+".example.com")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = r.db.Exec(`DELETE FROM domains WHERE id = $1`, domainID) })
	_, err = r.db.Exec(`INSERT INTO dns_zones (domain_id, primary_confirmed_at, primary_confirmed_revision, primary_confirmed_node_id)
		VALUES ($1, NOW(), 1, $2)`, domainID, r.source)
	require.NoError(t, err)
	r.svc.WithDNSSEC(&fakeDNSSEC{})
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.ErrorIs(t, err, service.ErrClusterMoveUnavailable)
	assert.Nil(t, m)
}

// The rollback's cluster check and its pointer move back to the source
// share one transaction under the fleet lock, so a stage cannot start in
// between. A trigger records whether each pointer write of the account
// ran while its transaction held the fleet lock.
func TestClusterGuardMigrationRollbackMovesPointerUnderFleetLock(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newMigrationGuardRun(t)
	table := "b6_pointer_moves_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	fn := table + "_fn"
	_, err := r.db.Exec(`CREATE TABLE ` + table + ` (node_id uuid, fleet_locked bool)`)
	require.NoError(t, err)
	_, err = r.db.Exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO ` + table + ` SELECT NEW.node_id, EXISTS (SELECT 1 FROM pg_locks
				WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted
				AND ((classid::bigint << 32) | objid::bigint) = (hashtextextended('dns_fleet_activation', 0) & x'ffffffffffffffff'::bigint));
			RETURN NULL;
		END $$`)
	require.NoError(t, err)
	_, err = r.db.Exec(`CREATE TRIGGER ` + table + ` AFTER UPDATE OF node_id ON accounts
		FOR EACH ROW WHEN (NEW.id = '` + r.accountID.String() + `') EXECUTE FUNCTION ` + fn + `()`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = r.db.Exec(`DROP TRIGGER IF EXISTS ` + table + ` ON accounts`)
		_, _ = r.db.Exec(`DROP FUNCTION IF EXISTS ` + fn + `()`)
		_, _ = r.db.Exec(`DROP TABLE IF EXISTS ` + table)
	})

	r.backups.restoreErr = errors.New("restore repo unavailable")
	m, err := r.svc.Start(t.Context(), service.TenantMigrationInput{AccountID: r.accountID, ToNodeID: r.dest})
	require.NoError(t, err)
	_, err = r.svc.Run(t.Context(), m)
	require.Error(t, err)
	assert.Equal(t, r.source, r.accountNode(t), "a standalone fleet still rolls back")
	assert.Equal(t, []uuid.UUID{r.dest}, r.tenantDeletes)

	rows, err := r.db.Query(`SELECT node_id, fleet_locked FROM ` + table)
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	moves := map[uuid.UUID]bool{}
	for rows.Next() {
		var node uuid.UUID
		var locked bool
		require.NoError(t, rows.Scan(&node, &locked))
		moves[node] = locked
	}
	require.NoError(t, rows.Err())
	require.Contains(t, moves, r.dest)
	require.Contains(t, moves, r.source)
	assert.True(t, moves[r.dest], "the forward move holds the fleet lock")
	assert.True(t, moves[r.source], "the move back holds the fleet lock with its cluster check")
}
