package orphans_test

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/orphans"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func openOrphansTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// scanFixture is one tenant homed on one node that owns one resource of
// every kind the agent's ListResources reports. agentRefs is what the agent
// holds for that tenant: the same resources, keyed the way the push hooks
// key them on the wire.
type scanFixture struct {
	nodeID    uuid.UUID
	accountID uuid.UUID
	domain    string
	agentRefs []*agentv1.ResourceRef
}

func seedScanFixture(t *testing.T, db *sql.DB) scanFixture {
	t.Helper()
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	node := &models.Node{
		Name:        "orphan-scan-" + suffix,
		Hostname:    "orphan-scan-" + suffix,
		IPAddress:   "192.0.2.10",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))

	ownerID, userID, accountID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'owner', 'active')`,
		ownerID, "scan-owner-"+suffix, "scan-owner-"+suffix+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "scan-acct-"+suffix, "scan-acct-"+suffix+"@example.test")
	require.NoError(t, err)
	domainName := "scan-" + suffix + ".test"
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, $4, 'active', $5)`,
		accountID, userID, ownerID, node.ID, domainName)
	require.NoError(t, err)

	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM cron_jobs WHERE account_id = $1`,
			`DELETE FROM database_users WHERE account_id = $1`,
			`DELETE FROM databases WHERE account_id = $1`,
			`DELETE FROM email_forwarders WHERE account_id = $1`,
			`DELETE FROM email_accounts WHERE account_id = $1`,
			`DELETE FROM subdomains WHERE account_id = $1`,
			`DELETE FROM domains WHERE account_id = $1`,
			`DELETE FROM accounts WHERE id = $1`,
		} {
			if _, err := db.Exec(q, accountID); err != nil {
				t.Logf("cleanup %q: %v", q, err)
			}
		}
		if _, err := db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, ownerID); err != nil {
			t.Logf("cleanup users: %v", err)
		}
		if _, err := db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID); err != nil {
			t.Logf("cleanup node: %v", err)
		}
	})

	domain := &models.Domain{
		AccountID:            accountID,
		Name:                 domainName,
		OwnershipVerifiedVia: models.OwnershipViaLegacy,
		Type:                 models.DomainTypeAddon,
		DocumentRoot:         "/home/scan/public_html",
		Status:               models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(ctx, domain))
	sub := &models.Subdomain{
		DomainID:     domain.ID,
		AccountID:    accountID,
		Prefix:       "blog",
		DocumentRoot: "public_html/blog",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(ctx, sub))
	mailbox := &models.EmailAccount{
		AccountID:    accountID,
		DomainID:     domain.ID,
		LocalPart:    "alice",
		PasswordHash: "x",
		QuotaMB:      100,
		Status:       models.EmailStatusActive,
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(ctx, mailbox))
	fwd := &models.EmailForwarder{
		AccountID:   accountID,
		DomainID:    domain.ID,
		Source:      "info@" + domainName,
		Destination: "someone@example.org",
	}
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(ctx, fwd))
	// A second destination for the same source is its own forwarder.
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(ctx, &models.EmailForwarder{
		AccountID:   accountID,
		DomainID:    domain.ID,
		Source:      "info@" + domainName,
		Destination: "other@example.org",
	}))
	database := &models.Database{
		AccountID: accountID,
		Name:      "scan_db_" + suffix,
		Engine:    "mariadb",
		Username:  "scan_owner_" + suffix,
	}
	require.NoError(t, repo.NewDatabaseRepo(db).Create(ctx, database))
	dbUser := &models.DatabaseUser{AccountID: accountID, Engine: "mariadb", Username: "scan_user_" + suffix}
	require.NoError(t, repo.NewDatabaseUserRepo(db).Create(ctx, dbUser))
	job := &models.CronJob{AccountID: accountID, Schedule: "@daily", Command: "true", Enabled: true}
	require.NoError(t, repo.NewCronJobRepo(db).Create(ctx, job))

	tenant := accountID.String()
	return scanFixture{
		nodeID:    node.ID,
		accountID: accountID,
		domain:    domainName,
		agentRefs: []*agentv1.ResourceRef{
			{TenantId: tenant, ResourceType: "tenant", ResourceId: tenant},
			{TenantId: tenant, ResourceType: "domain", ResourceId: domainName},
			{TenantId: tenant, ResourceType: "subdomain", ResourceId: "blog." + domainName},
			{TenantId: tenant, ResourceType: "email", ResourceId: "alice@" + domainName},
			{TenantId: tenant, ResourceType: "email_forwarder", ResourceId: "info@" + domainName + ":someone@example.org"},
			{TenantId: tenant, ResourceType: "email_forwarder", ResourceId: "info@" + domainName + ":other@example.org"},
			{TenantId: tenant, ResourceType: "database", ResourceId: database.Name},
			{TenantId: tenant, ResourceType: "database_user", ResourceId: "mariadb:" + dbUser.Username},
			{TenantId: tenant, ResourceType: "cron_job", ResourceId: job.ID.String()},
		},
	}
}

func refsOf(p []*agentv1.ResourceRef) []orphans.Ref {
	out := make([]orphans.Ref, 0, len(p))
	for _, r := range p {
		out = append(out, orphans.Ref{TenantID: r.GetTenantId(), ResourceType: r.GetResourceType(), ResourceID: r.GetResourceId()})
	}
	return out
}

// TestPanelResources_CoverEveryAgentResourceKind is the regression guard for
// the scanner flagging live subdomains, forwarders, database users and cron
// jobs as orphans: every kind the agent reports must be in the panel's view,
// keyed the way the agent keys it.
func TestPanelResources_CoverEveryAgentResourceKind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)

	lister := orphans.BuildPanelResourcesFn(repo.NewResourceRefRepo(db))
	panel, err := lister(context.Background(), fix.nodeID)
	require.NoError(t, err)

	diff := orphans.Diff(panel, refsOf(fix.agentRefs))
	assert.Empty(t, diff.AgentOnly, "live panel resources must not be reported as agent-side orphans")
	assert.Empty(t, diff.PanelOnly, "every panel resource the agent holds must match its agent key")
}

// TestPanelResources_SkipsSoftDeletedRows proves a soft-deleted mailbox or
// subdomain row no longer counts as panel-owned, so a copy the agent still
// holds surfaces as an orphan.
func TestPanelResources_SkipsSoftDeletedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)

	_, err := db.Exec(`UPDATE subdomains SET status = 'deleted' WHERE account_id = $1`, fix.accountID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE email_accounts SET status = 'deleted' WHERE account_id = $1`, fix.accountID)
	require.NoError(t, err)

	lister := orphans.BuildPanelResourcesFn(repo.NewResourceRefRepo(db))
	panel, err := lister(context.Background(), fix.nodeID)
	require.NoError(t, err)

	diff := orphans.Diff(panel, refsOf(fix.agentRefs))
	tenant := fix.accountID.String()
	assert.ElementsMatch(t, []orphans.Ref{
		{TenantID: tenant, ResourceType: "email", ResourceID: "alice@" + fix.domain},
		{TenantID: tenant, ResourceType: "subdomain", ResourceID: "blog." + fix.domain},
	}, diff.AgentOnly)
	assert.Empty(t, diff.PanelOnly)
}

// dbScanner wires a Scanner to the real panel repos and node_events, with a
// fake agent standing in for ListResources.
func dbScanner(t *testing.T, db *sql.DB, nodeID uuid.UUID, agent orphans.AgentLister) *orphans.Scanner {
	t.Helper()
	events := repo.NewNodeEventRepo(db)
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: nodeID, AgentURL: "agent:1"}}, nil
		},
		PanelResources: orphans.BuildPanelResourcesFn(repo.NewResourceRefRepo(db)),
		IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return agent, nil
		},
		Emit:          orphans.BuildEmitFn(events),
		ResolveStale:  orphans.BuildResolveStaleFn(events),
		ScanStartedAt: events.ScanStartedAt,
		Interval:      time.Hour,
		Logger:        quietLogger(),
	})
	require.NoError(t, err)
	return s
}

func unresolvedDrift(t *testing.T, db *sql.DB, nodeID uuid.UUID, eventType, resourceType, resourceID string) (found, unresolved bool) {
	t.Helper()
	var resolvedAt sql.NullTime
	err := db.QueryRow(`SELECT resolved_at FROM node_events
		WHERE node_id = $1 AND event_type = $2 AND resource_type = $3 AND resource_id = $4`,
		nodeID, eventType, resourceType, resourceID).Scan(&resolvedAt)
	if err == sql.ErrNoRows {
		return false, false
	}
	require.NoError(t, err)
	return true, !resolvedAt.Valid
}

func seedDriftEvent(t *testing.T, db *sql.DB, nodeID, accountID uuid.UUID, eventType, resourceType, resourceID string, resolved bool) {
	t.Helper()
	tenant := accountID.String()
	_, err := repo.NewNodeEventRepo(db).Insert(context.Background(), &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      "scan:" + eventType + ":" + tenant + ":" + resourceType + ":" + resourceID,
		EventType:    eventType,
		Severity:     models.EventSeverityWarn,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Message:      "seeded drift",
		Metadata:     []byte(`{"tenant_id":"` + tenant + `"}`),
		OccurredAt:   time.Now().Add(-48 * time.Hour),
	})
	require.NoError(t, err)
	if resolved {
		require.NoError(t, repo.NewNodeEventRepo(db).ResolveByResource(context.Background(), nodeID, resourceType, resourceID))
	}
}

// TestScan_ResolvesDriftThePanelNowOwns covers the rows the old scanner left
// behind: an orphan_detected row for a resource the panel owns is stale once
// a scan finds no drift for it, and must leave the unresolved feed (and the
// orphan_unresolved alert) instead of staying there forever.
func TestScan_ResolvesDriftThePanelNowOwns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)

	fqdn := "blog." + fix.domain
	seedDriftEvent(t, db, fix.nodeID, fix.accountID, orphans.EventOrphanDetected, "subdomain", fqdn, false)
	seedDriftEvent(t, db, fix.nodeID, fix.accountID, orphans.EventResourceMissing, "email", "alice@"+fix.domain, false)

	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: fix.agentRefs}}
	require.NoError(t, dbScanner(t, db, fix.nodeID, agent).Scan(context.Background()))

	found, unresolved := unresolvedDrift(t, db, fix.nodeID, orphans.EventOrphanDetected, "subdomain", fqdn)
	require.True(t, found)
	assert.False(t, unresolved, "orphan_detected for a panel-owned subdomain must be resolved by the scan")
	found, unresolved = unresolvedDrift(t, db, fix.nodeID, orphans.EventResourceMissing, "email", "alice@"+fix.domain)
	require.True(t, found)
	assert.False(t, unresolved, "resource_missing for a mailbox the agent reports must be resolved by the scan")
}

// TestScan_ReopensResolvedDriftThatReturns proves a drift row resolved
// earlier (by an operator, or by a scan that no longer saw it) comes back
// into the feed when the same drift is detected again. Without it the
// deterministic event id would swallow the new detection.
func TestScan_ReopensResolvedDriftThatReturns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)

	ghost := "ghost." + fix.domain
	seedDriftEvent(t, db, fix.nodeID, fix.accountID, orphans.EventOrphanDetected, "subdomain", ghost, true)

	refs := append([]*agentv1.ResourceRef{}, fix.agentRefs...)
	refs = append(refs, &agentv1.ResourceRef{TenantId: fix.accountID.String(), ResourceType: "subdomain", ResourceId: ghost})
	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: refs}}
	require.NoError(t, dbScanner(t, db, fix.nodeID, agent).Scan(context.Background()))

	found, unresolved := unresolvedDrift(t, db, fix.nodeID, orphans.EventOrphanDetected, "subdomain", ghost)
	require.True(t, found)
	assert.True(t, unresolved, "drift detected again must reopen its resolved row")
}

func TestScan_KeepsDriftReceivedDuringScan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)
	ghost := "new." + fix.domain
	stale := "old." + fix.domain
	seedDriftEvent(t, db, fix.nodeID, fix.accountID, orphans.EventOrphanDetected, "subdomain", stale, false)
	events := repo.NewNodeEventRepo(db)
	lister := orphans.BuildPanelResourcesFn(repo.NewResourceRefRepo(db))
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: fix.nodeID}}, nil
		},
		PanelResources: func(ctx context.Context, nodeID uuid.UUID) ([]orphans.Ref, error) {
			// This event arrives after ListResources took its snapshot. Its
			// old occurred_at models a delayed report from the agent.
			seedDriftEvent(t, db, fix.nodeID, fix.accountID, orphans.EventOrphanDetected, "subdomain", ghost, false)
			return lister(ctx, nodeID)
		},
		IsHealthy: func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: fix.agentRefs}}, nil
		},
		Emit: orphans.BuildEmitFn(events), ResolveStale: orphans.BuildResolveStaleFn(events),
		ScanStartedAt: events.ScanStartedAt,
		Interval:      time.Hour, Logger: quietLogger(),
	})
	require.NoError(t, err)
	require.NoError(t, s.Scan(t.Context()))
	found, open := unresolvedDrift(t, db, fix.nodeID, orphans.EventOrphanDetected, "subdomain", ghost)
	require.True(t, found)
	assert.True(t, open, "an older inventory cannot resolve a newly received finding")
	found, open = unresolvedDrift(t, db, fix.nodeID, orphans.EventOrphanDetected, "subdomain", stale)
	require.True(t, found)
	assert.False(t, open, "the completed scan must still resolve older stale findings")
}

// The scan diffs whatever agent answers against the scanned node's
// rows. Only that node's agent may answer, or another node's inventory
// is reported as this node's drift.
func TestBuildDialFnOnlyTalksToTheScannedNodesAgent(t *testing.T) {
	fleet := catest.NewFleet(t)
	dial := orphans.BuildDialFn(fleet.NodeTLS(t))
	scanned := uuid.New()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	endpoint, _ := fleet.ServeAgentTLS(t, fleet.AgentLeaf(t, uuid.New()))
	lister, err := dial(ctx, orphans.ScannableNode{
		ID:       scanned,
		AgentURL: endpoint,
	})
	require.NoError(t, err, "the dial is lazy; the handshake happens on the first call")
	_, err = lister.ListResources(ctx)
	require.ErrorContains(t, err, "does not match node")
	require.NoError(t, lister.Close())

	endpoint, handshake := fleet.ServeAgentTLS(t, fleet.AgentLeaf(t, scanned))
	lister, err = dial(ctx, orphans.ScannableNode{
		ID:       scanned,
		AgentURL: endpoint,
	})
	require.NoError(t, err)
	_, err = lister.ListResources(ctx)
	require.Error(t, err, "nothing speaks gRPC behind the test listener")
	catest.RequireHandshake(t, handshake)
	require.NoError(t, lister.Close())
}

func TestPanelResourcesOmitsWithheldForwarders(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openOrphansTestDB(t)
	fix := seedScanFixture(t, db)
	_, err := db.Exec("UPDATE domains SET ownership_verified_at=NULL, ownership_verified_via=NULL WHERE account_id=$1", fix.accountID)
	require.NoError(t, err)
	refs := repo.NewResourceRefRepo(db)
	got, err := orphans.BuildPanelResourcesFn(refs)(t.Context(), fix.nodeID)
	require.NoError(t, err)
	var expected []orphans.Ref
	for _, ref := range refsOf(fix.agentRefs) {
		if ref.ResourceType == "email_forwarder" {
			owners, err := refs.Owners(t.Context(), ref.ResourceType, ref.ResourceID)
			require.NoError(t, err)
			require.Contains(t, owners, fix.accountID)
		} else {
			expected = append(expected, ref)
		}
	}
	require.ElementsMatch(t, expected, got)
}
