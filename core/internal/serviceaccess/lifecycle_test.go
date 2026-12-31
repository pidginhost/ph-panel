package serviceaccess

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func fixture(t *testing.T) (*Accounts, *models.ServiceClient, *models.Node) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := t.Context()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL required")
	}
	db, err := sql.Open("postgres", url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, coredb.RunMigrations(url, os.DirFS("../../migrations")))
	marker := "b" + uuid.NewString()[:10]
	n := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.10", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 1}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, n))
	u := &models.User{Username: marker, Email: marker + "@example.invalid", PasswordHash: "x", Role: "reseller", Status: "active", AllowedNodeIDs: []string{n.ID.String()}}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, u))
	p := &models.Plan{Kind: "static", Name: marker, MaxDomains: 2, CreatedBy: &u.ID}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
	c := &models.ServiceClient{ID: uuid.New(), ResellerID: u.ID, PlanID: p.ID}
	_, err = db.Exec("INSERT INTO service_clients(id,name,reseller_id,plan_id)VALUES($1,$2,$3,$4)", c.ID, marker, u.ID, p.ID)
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []struct {
			query string
			id    uuid.UUID
		}{
			{"DELETE FROM service_accounts WHERE client_id=$1", c.ID}, {"DELETE FROM service_clients WHERE id=$1", c.ID}, {"DELETE FROM accounts WHERE reseller_id=$1", u.ID}, {"DELETE FROM plans WHERE id=$1", p.ID}, {"DELETE FROM users WHERE parent_id=$1 OR id=$1", u.ID}, {"DELETE FROM nodes WHERE id=$1", n.ID},
		} {
			_, err := db.Exec(q.query, q.id)
			require.NoError(t, err)
		}
	})
	return &Accounts{DB: db}, c, n
}

func TestRunnerServiceLifecycle(t *testing.T) {
	s, c, n := fixture(t)
	ctx := t.Context()
	l := Limits{2, 512, 1024}
	const ref = "order-123"
	_, _, err := s.Ensure(ctx, c, ref, "user1", l)
	require.ErrorIs(t, err, NoCapacity)
	_, err = s.Get(ctx, c, ref)
	require.ErrorIs(t, err, Missing)
	require.NoError(t, repo.NewNodeHealthRepo(s.DB).Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}}))
	type result struct {
		v       *View
		created bool
		err     error
	}
	var wg sync.WaitGroup
	results := make([]result, 10)
	for i := range results {
		wg.Go(func() { results[i].v, results[i].created, results[i].err = s.Ensure(ctx, c, ref, "user1", l) })
	}
	wg.Wait()
	created := 0
	for _, r := range results {
		require.NoError(t, r.err)
		require.Equal(t, "provisioning", r.v.State)
		require.Equal(t, results[0].v.ID, r.v.ID)
		require.Equal(t, l, r.v.Limits)
		require.Equal(t, n.Hostname, r.v.Node.Hostname)
		if r.created {
			created++
		}
	}
	require.Equal(t, 1, created)
	v := results[0].v
	var count int
	require.NoError(t, s.DB.QueryRow("SELECT count(*) FROM users WHERE parent_id=$1", c.ResellerID).Scan(&count))
	require.Equal(t, 1, count)
	repeat, _, err := s.Ensure(ctx, c, ref, "user1", Limits{1, 1, 1})
	require.NoError(t, err)
	require.Equal(t, l, repeat.Limits)
	_, _, err = s.Ensure(ctx, c, ref, "user2", l)
	require.ErrorIs(t, err, Mismatch)
	_, err = s.Get(ctx, &models.ServiceClient{ID: uuid.New()}, ref)
	require.ErrorIs(t, err, Missing)
	runner := &Runner{db: s.DB, apply: func(context.Context, job) error { return errors.New("certificate") }, inspect: func(context.Context, job) (*agentv1.GetAccountStateResponse, error) {
		return nil, errors.New("offline")
	}}
	// Restrict test leases to this client even when CI runs multiple packages.
	runner.client = c.ID
	more, err := runner.step(ctx)
	require.NoError(t, err)
	require.True(t, more)
	pending, err := s.Get(ctx, c, ref)
	require.NoError(t, err)
	require.Equal(t, "node_unavailable", pending.Operation.LastError)
	_, err = s.DB.Exec("UPDATE service_accounts SET next_attempt_at=now() WHERE client_id=$1", c.ID)
	require.NoError(t, err)
	j, err := runner.claim(ctx)
	require.NoError(t, err)
	_, err = runner.claim(ctx)
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, err = s.SetBillingHold(ctx, c, ref, true)
	require.NoError(t, err)
	require.NoError(t, runner.finish(ctx, j, ""))
	runner.inspect = func(_ context.Context, j job) (*agentv1.GetAccountStateResponse, error) {
		return &agentv1.GetAccountStateResponse{Present: true, DiskLimitMb: 512, Suspended: true}, nil
	}
	more, err = runner.step(ctx)
	require.NoError(t, err)
	require.True(t, more)
	_, err = s.DB.Exec("UPDATE accounts SET status='suspended' WHERE id=$1", v.ID)
	require.NoError(t, err)
	v, err = s.SetBillingHold(ctx, c, ref, false)
	require.NoError(t, err)
	require.Equal(t, "suspended", v.State)
	require.Equal(t, "owner", *v.Suspension)
	_, err = s.DB.Exec("UPDATE accounts SET suspension_reason='bandwidth',bandwidth_used_mb=2050 WHERE id=$1", v.ID)
	require.NoError(t, err)
	v, err = s.SetLimits(ctx, c, ref, Limits{1, 42, 3100})
	require.NoError(t, err)
	require.Equal(t, "active", v.State)
	require.Nil(t, v.Suspension)
	_, err = s.Remove(ctx, c, ref)
	require.NoError(t, err)
	_, err = s.Remove(ctx, c, ref)
	require.NoError(t, err)
	require.NoError(t, s.DB.QueryRow("SELECT count(*) FROM service_removals WHERE client_id=$1", c.ID).Scan(&count))
	require.Equal(t, 1, count)
	_, err = s.SetBillingHold(ctx, c, ref, false)
	require.ErrorIs(t, err, RefUsed)
	runner.apply = func(ctx context.Context, j job) error {
		return service.NewAccountService(s.DB, nil, nil).TerminateRecords(ctx, j.tenant, j.node)
	}
	runner.inspect = func(context.Context, job) (*agentv1.GetAccountStateResponse, error) {
		return &agentv1.GetAccountStateResponse{}, nil
	}
	more, err = runner.step(ctx)
	require.NoError(t, err)
	require.True(t, more)
	v, err = s.Get(ctx, c, ref)
	require.NoError(t, err)
	require.Equal(t, "removed", v.State)
	_, err = s.DB.Exec("UPDATE service_accounts SET removed_at=now()-interval '31 days' WHERE client_id=$1", c.ID)
	require.NoError(t, err)
	_, err = s.Get(ctx, c, ref)
	require.ErrorIs(t, err, Missing)
	_, _, err = s.Ensure(ctx, c, ref, "user1", l)
	require.ErrorIs(t, err, RefUsed)
}

func TestServiceNodeHistory(t *testing.T) {
	s, c, n := fixture(t)
	ctx := t.Context()
	entries, err := s.Nodes(ctx, c)
	require.NoError(t, err)
	require.Equal(t, []Destination{{Name: n.Hostname, Addresses: []string{n.IPAddress}, Former: []string{}}}, entries)
	_, err = s.DB.Exec("UPDATE nodes SET ip_address='192.0.2.11',ipv6_address='2001:db8::1' WHERE id=$1", n.ID)
	require.NoError(t, err)
	entries, err = s.Nodes(ctx, c)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.ElementsMatch(t, []string{"192.0.2.11", "2001:db8::1"}, entries[0].Addresses)
	require.Equal(t, []string{n.IPAddress}, entries[0].Former)
	_, err = s.DB.Exec("UPDATE service_node_addresses SET last_seen=now()-interval '366 days' WHERE node_id=$1", n.ID)
	require.NoError(t, err)
	entries, err = s.Nodes(ctx, c)
	require.NoError(t, err)
	require.Empty(t, entries[0].Former)
	_, err = s.DB.Exec("UPDATE nodes SET status='disabled' WHERE id=$1", n.ID)
	require.NoError(t, err)
	_, err = s.DB.Exec("UPDATE nodes SET ip_address='192.0.2.12' WHERE id=$1", n.ID)
	require.NoError(t, err)
	_, err = s.DB.Exec("DELETE FROM nodes WHERE id=$1", n.ID)
	require.NoError(t, err)
	entries, err = s.Nodes(ctx, c)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Empty(t, entries[0].Addresses)
	require.ElementsMatch(t, []string{"192.0.2.11", "2001:db8::1"}, entries[0].Former)
}

// The fleet can move into a zone after its account's removal was accepted.
// The worker then refuses before it calls the node: NewRunner gets no
// pusher here, so a call would panic.
func TestRunnerKeepsNameserverZone(t *testing.T) {
	s, c, n := fixture(t)
	ctx := t.Context()
	require.NoError(t, repo.NewNodeHealthRepo(s.DB).Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}}))
	v, _, err := s.Ensure(ctx, c, "ns", "user1", Limits{2, 512, 1024})
	require.NoError(t, err)
	zone := "z" + uuid.NewString()[:8] + ".test"
	_, err = s.DB.Exec(`WITH d AS (INSERT INTO domains (account_id, name, document_root) VALUES ($1, $2, 'x') RETURNING id),
		z AS (INSERT INTO dns_zones (domain_id) SELECT id FROM d RETURNING id)
		INSERT INTO dns_records (zone_id, type, name, content, ttl) SELECT id, 'A', 'ns1', '192.0.2.10', 3600 FROM z`, v.ID, zone)
	require.NoError(t, err)
	prev, err := repo.NewSystemSettingsRepo(s.DB).Get(ctx, service.FleetNameserversKey)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := s.DB.Exec(`DELETE FROM system_settings WHERE key=$1`, service.FleetNameserversKey)
		require.NoError(t, err)
		if prev != "" {
			_, err = s.DB.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, prev)
			require.NoError(t, err)
		}
	})
	_, err = s.DB.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.FleetNameserversKey,
		`{"version":1,"revision":1,"entries":[{"name":"ns1.`+zone+`","node_id":"`+n.ID.String()+`"}]}`)
	require.NoError(t, err)

	err = NewRunner(s.DB, nil, nil).apply(ctx, job{op: "remove", tenant: v.ID, node: n.ID})
	require.ErrorIs(t, err, repo.ErrZoneHoldsNameservers)
	var kept int
	require.NoError(t, s.DB.QueryRow(`SELECT count(*) FROM dns_zones z JOIN domains d ON d.id=z.domain_id WHERE d.account_id=$1`, v.ID).Scan(&kept))
	require.Equal(t, 1, kept)
}
