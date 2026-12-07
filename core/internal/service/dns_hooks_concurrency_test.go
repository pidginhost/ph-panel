package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func lockDNSZone(t *testing.T, db *sql.DB, zoneID uuid.UUID) (*sql.Tx, int) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var id uuid.UUID
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT id FROM dns_zones WHERE id=$1 FOR UPDATE`, zoneID).Scan(&id))
	var pid int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
	return tx, pid
}

func waitForDNSLock(t *testing.T, db *sql.DB, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
}

func TestDNSHooksPreserveConcurrentTenantRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, name := range []string{"default creation", "node move", "node move collision"} {
		t.Run(name, func(t *testing.T) {
			move := name != "default creation"
			f := newApexFixture(t)
			var recordID uuid.UUID
			event := service.Event{Type: service.EventDomainCreated, AccountID: f.accountID, Domain: f.domain}
			if move {
				recordID = f.seed(t, models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestOldNodeIP})[0].ID
				_, err := f.db.Exec(`UPDATE accounts SET node_id=$1 WHERE id=$2`, f.newNodeID, f.accountID)
				require.NoError(t, err)
				event.Type = service.EventAccountNodeChanged
				event.NodeID, event.PreviousNodeID = &f.newNodeID, &f.oldNodeID
			}
			if name == "node move collision" {
				f.seed(t, models.DnsRecord{Type: "A", Name: "@", TTL: 600, Content: apexTestNewNodeIP})
			}
			tx, pid := lockDNSZone(t, f.db, f.zone.ID)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.events.Emit(ctx, event)
			}()
			waitForDNSLock(t, f.db, pid)
			if move {
				_, err := tx.ExecContext(ctx, `UPDATE dns_records SET content=$2 WHERE id=$1`, recordID, apexTestCDNIP)
				require.NoError(t, err)
			} else {
				_, err := tx.ExecContext(ctx, `INSERT INTO dns_records (zone_id,type,name,content,ttl) VALUES ($1,'CNAME','@','cdn.example.net.',300)`, f.zone.ID)
				require.NoError(t, err)
			}
			require.NoError(t, tx.Commit())
			<-done
			got := f.owner(t, "@")
			if move {
				record, err := f.records.FindByID(t.Context(), recordID)
				require.NoError(t, err)
				require.NotNil(t, record, "node move must not delete a concurrent tenant edit")
				require.Equal(t, apexTestCDNIP, record.Content, "node move must not overwrite a concurrent tenant edit")
			} else {
				require.Len(t, got, 1, "default creation must recheck tenant records after waiting")
				require.Equal(t, "CNAME", got[0].Type)
			}
		})
	}
}

func TestDNSHooksNodeMoveRollsBackFailedPass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	seeded := f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", Content: apexTestOldNodeIP, TTL: 300},
		models.DnsRecord{Type: "A", Name: "www", Content: apexTestOldNodeIP, TTL: 600},
	)
	_, err := f.db.Exec(`UPDATE accounts SET node_id=$1 WHERE id=$2`, f.newNodeID, f.accountID)
	require.NoError(t, err)
	_, err = f.db.Exec(`ALTER TABLE dns_records ADD CONSTRAINT node_dns_test_failure CHECK (zone_id <> '` + f.zone.ID.String() + `' OR name <> 'www' OR content <> '` + apexTestNewNodeIP + `')`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.db.Exec(`ALTER TABLE dns_records DROP CONSTRAINT node_dns_test_failure`)
		require.NoError(t, err)
	})
	emitted := false
	f.events.On(service.EventDomainDnsChanged, func(context.Context, service.Event) { emitted = true })
	ctx, pushErr := service.SynchronousAgentPushes(t.Context())
	f.events.Emit(ctx, service.Event{
		Type: service.EventAccountNodeChanged, AccountID: f.accountID,
		NodeID: &f.newNodeID, PreviousNodeID: &f.oldNodeID,
	})
	got, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, seeded, got, "a failed move must not leave half the zone on the destination")
	require.False(t, emitted, "a failed move must not publish a partial zone")
	require.ErrorContains(t, pushErr(), "node_dns_test_failure", "CLI callers must receive a failed DNS write")
}

func TestMailDNSDiscardsPreviousNodeResult(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	seeded := f.seed(t, models.DnsRecord{Type: "A", Name: "mail", Content: apexTestNewNodeIP, TTL: 3600, Managed: true})
	tx, pid := lockDNSZone(t, f.db, f.zone.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.mailDNS(nil).EnsureForDomain(ctx, f.accountID, f.domain.ID, f.nodeID) }()
	waitForDNSLock(t, f.db, pid)
	// The account moves while the old node's RPC is in flight. Its result
	// must not overwrite records already published for the current placement.
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET node_id=NULL WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	require.Equal(t, seeded, f.list(t))
}

func TestMailDNSDefersMigrationReplayUntilCutover(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	seeded := f.seed(t, models.DnsRecord{Type: "A", Name: "mail", Content: apexTestNewNodeIP, TTL: 3600, Managed: true})
	_, err := f.db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id) VALUES ($1,$2,$2)`, f.accountID, f.nodeID)
	require.NoError(t, err)
	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))
	require.Equal(t, seeded, f.list(t), "provisioning replay must not switch mail to an unrestored destination")
	_, err = f.db.Exec(`UPDATE account_migrations SET status='success', finished_at=NOW() WHERE account_id=$1`, f.accountID)
	require.NoError(t, err)
	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))
	require.Equal(t, mailDNSTestIPv4, findOwner(f.list(t), "A", "mail").Content)
}

func TestDNSHooksSynchronousMailSeedReportsFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	dialErr := errors.New("mail agent unavailable")
	f.pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) { return nil, dialErr })
	events := service.NewEventDispatcher()
	hooks := service.RegisterDNSHooks(events, f.zones, f.records, f.domains, f.nodes, f.accounts, service.NewZoneCreator(f.db))
	hooks.WithMailDNS(f.mailDNS(events))
	ctx, pushErr := service.SynchronousAgentPushes(t.Context())
	events.Emit(ctx, service.Event{Type: service.EventAccountNodeChanged, AccountID: f.accountID, NodeID: &f.nodeID})
	require.ErrorIs(t, pushErr(), dialErr, "CLI work must wait for mail DNS and return its failure")
}
