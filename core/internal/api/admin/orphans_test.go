package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// orphanFixture sets up a node + an account belonging to a fresh
// reseller so the AdoptOrphan tests have a stable target without
// reaching into other tests' fixtures. Returns the node id, account
// id, and a cleanup that drops everything in reverse-FK order.
type orphanFixture struct {
	NodeID    uuid.UUID
	AccountID uuid.UUID
	UserID    uuid.UUID
	Username  string
	Cleanup   func()
}

func seedOrphanFixture(t *testing.T, db *sql.DB) orphanFixture {
	t.Helper()

	suffix := uuid.NewString()[:8]
	nodeID, nodeCleanup := seedFleetNode(t, db, nil)
	// CreateAccount below places the tenant via the placer, which needs a
	// fresh node_health row for the node to count as eligible.
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: nodeID}))

	// Account is created via the same service path normal panel users
	// take so all FK and trigger plumbing is exercised. ResellerID
	// borrows the test owner row from setupTestRouterWithEvents — the
	// helper guarantees that user exists before any test runs.
	userRepo := repo.NewUserRepo(db)
	owner, err := userRepo.FindByUsername(context.Background(), "test-admin-owner")
	require.NoError(t, err)
	require.NotNil(t, owner, "test-admin-owner must be seeded by setupTestRouterWithEvents")

	svc := service.NewAccountService(db, nil, nil)
	acct, user, err := svc.CreateAccount(context.Background(), service.CreateAccountInput{
		Username:   "orphan-" + suffix,
		Email:      "orphan-" + suffix + "@test.local",
		Password:   "testpass",
		ResellerID: owner.ID,
		MainDomain: "orphan-" + suffix + ".test.local",
	})
	require.NoError(t, err)

	// Pin the account to the test node so node-scoped queries find it.
	// Reload first: CreateAccount returns a struct that does not hydrate
	// runtime_name (the column is filled by its DB default), and a blind
	// Update would write an empty runtime_name that fails the
	// accounts_runtime_name_check constraint.
	accountRepo := repo.NewAccountRepo(db)
	acct, err = accountRepo.FindByID(context.Background(), acct.ID)
	require.NoError(t, err)
	acct.NodeID = &nodeID
	require.NoError(t, accountRepo.Update(context.Background(), acct))

	cleanup := func() {
		// Order: domains → accounts → users → nodes — accounts.user_id
		// FKs the user row, domain.account_id FKs the account row.
		_, _ = db.Exec("DELETE FROM domains WHERE account_id = $1", acct.ID)
		_, _ = db.Exec("DELETE FROM node_events WHERE node_id = $1", nodeID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", user.ID)
		nodeCleanup()
	}

	return orphanFixture{
		NodeID:    nodeID,
		AccountID: acct.ID,
		UserID:    user.ID,
		Username:  user.Username,
		Cleanup:   cleanup,
	}
}

// adoptCounter wires recording handlers into the test dispatcher for
// every event AgentPushHooks would normally translate into a
// ChangeRequest CREATE/UPDATE push. The whole point of orphan
// adoption is that NONE of these fire — adoption writes to the panel
// DB only, never the event bus. Tests assert all counters are 0.
type adoptCounter struct {
	domainCreated    atomic.Int32
	domainDeleted    atomic.Int32
	domainDnsChanged atomic.Int32
	subdomainCreated atomic.Int32
	emailCreated     atomic.Int32
	databaseCreated  atomic.Int32
	forwarderCreated atomic.Int32
	accountCreated   atomic.Int32
	accountUpdated   atomic.Int32
	tenantStatusChng atomic.Int32
}

func (c *adoptCounter) wire(d *service.EventDispatcher) {
	d.On(service.EventDomainCreated, func(_ context.Context, _ service.Event) { c.domainCreated.Add(1) })
	d.On(service.EventDomainDeleted, func(_ context.Context, _ service.Event) { c.domainDeleted.Add(1) })
	d.On(service.EventDomainDnsChanged, func(_ context.Context, _ service.Event) { c.domainDnsChanged.Add(1) })
	d.On(service.EventSubdomainCreated, func(_ context.Context, _ service.Event) { c.subdomainCreated.Add(1) })
	d.On(service.EventEmailCreated, func(_ context.Context, _ service.Event) { c.emailCreated.Add(1) })
	d.On(service.EventDatabaseCreated, func(_ context.Context, _ service.Event) { c.databaseCreated.Add(1) })
	d.On(service.EventEmailForwarderCreated, func(_ context.Context, _ service.Event) { c.forwarderCreated.Add(1) })
	d.On(service.EventAccountCreated, func(_ context.Context, _ service.Event) { c.accountCreated.Add(1) })
	d.On(service.EventAccountUpdated, func(_ context.Context, _ service.Event) { c.accountUpdated.Add(1) })
	d.On(service.EventTenantStatusChanged, func(_ context.Context, _ service.Event) { c.tenantStatusChng.Add(1) })
}

func (c *adoptCounter) assertAllZero(t *testing.T) {
	t.Helper()
	assert.Zero(t, c.domainCreated.Load(), "domain.created MUST NOT fire on adopt — would push CREATE back to agent")
	assert.Zero(t, c.domainDeleted.Load(), "domain.deleted")
	assert.Zero(t, c.domainDnsChanged.Load(), "domain.dns_changed")
	assert.Zero(t, c.subdomainCreated.Load(), "subdomain.created")
	assert.Zero(t, c.emailCreated.Load(), "email.created")
	assert.Zero(t, c.databaseCreated.Load(), "database.created")
	assert.Zero(t, c.forwarderCreated.Load(), "email_forwarder.created")
	assert.Zero(t, c.accountCreated.Load(), "account.created")
	assert.Zero(t, c.accountUpdated.Load(), "account.updated")
	assert.Zero(t, c.tenantStatusChng.Load(), "tenant.status_changed")
}

func adoptBody(t *testing.T, body map[string]string) *bytes.Buffer {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	return bytes.NewBuffer(b)
}

func seedOrphanDetectedEvent(t *testing.T, db *sql.DB, nodeID, accountID uuid.UUID, resourceType, resourceID string) {
	t.Helper()
	_, err := repo.NewNodeEventRepo(db).Insert(context.Background(), &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      "test:orphan_detected:" + uuid.NewString(),
		EventType:    "orphan_detected",
		Severity:     models.EventSeverityWarn,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Message:      "test fixture",
		Metadata:     []byte(fmt.Sprintf(`{"tenant_id":%q}`, accountID.String())),
		OccurredAt:   time.Now(),
	})
	require.NoError(t, err)
}

func TestAdoptOrphan_HappyPath_InsertsRowAndDoesNotDispatch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	counter := &adoptCounter{}
	counter.wire(events)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	domainName := "adopted-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", domainName)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 201, rec.Code, rec.Body.String())

	// Domain row landed with default type=addon, document_root=/home/<user>/<name>
	doms, err := repo.NewDomainRepo(db).ListByAccount(context.Background(), fix.AccountID)
	require.NoError(t, err)
	var found *models.Domain
	for i := range doms {
		if doms[i].Name == domainName {
			found = &doms[i]
			break
		}
	}
	require.NotNil(t, found, "adopted domain must exist in the panel DB")
	assert.Equal(t, models.DomainTypeAddon, found.Type)
	assert.Equal(t, "/home/"+fix.Username+"/"+domainName, found.DocumentRoot)
	assert.Equal(t, models.DomainStatusActive, found.Status)

	// orphan_adopted node_event was emitted for the fleet event feed.
	evs, _, err := repo.NewNodeEventRepo(db).ListFiltered(context.Background(), repo.EventFilter{
		NodeID: fix.NodeID, EventType: "orphan_adopted", Limit: 100,
	})
	require.NoError(t, err)
	require.Len(t, evs, 1, "exactly one orphan_adopted event")
	assert.Equal(t, "domain", evs[0].ResourceType)
	assert.Equal(t, domainName, evs[0].ResourceID)

	// And — critically — no CREATE/UPDATE events fired through the
	// dispatcher. AgentPushHooks would have translated any of these
	// into a ChangeRequest push back to the agent.
	counter.assertAllZero(t)
}

func TestAdoptOrphan_OperatorOverrides_TypeAndDocumentRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	domainName := "vanity-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", domainName)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
			"domain_type":   "parked",
			"document_root": "/srv/vanity",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 201, rec.Code, rec.Body.String())

	doms, err := repo.NewDomainRepo(db).ListByAccount(context.Background(), fix.AccountID)
	require.NoError(t, err)
	var found *models.Domain
	for i := range doms {
		if doms[i].Name == domainName {
			found = &doms[i]
			break
		}
	}
	require.NotNil(t, found)
	assert.Equal(t, models.DomainTypeParked, found.Type)
	assert.Equal(t, "/srv/vanity", found.DocumentRoot)
}

func TestAdoptOrphan_SameAccountDuplicate_Returns409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	domainName := "dup-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", domainName)

	body := adoptBody(t, map[string]string{
		"node_id":       fix.NodeID.String(),
		"tenant_id":     fix.AccountID.String(),
		"resource_type": "domain",
		"resource_id":   domainName,
	})
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 201, rec.Code, rec.Body.String())

	// Second adoption of the same name under the same account must
	// surface as 409 with a same-account message — distinct from the
	// cross-account conflict path tested below.
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", domainName)
	req2 := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
		}))
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)

	assert.Equal(t, 409, rec2.Code, rec2.Body.String())
	assert.Contains(t, rec2.Body.String(), "domain_already_adopted")
}

func TestAdoptOrphan_NameAdmissionConflicts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	fix := seedOrphanFixture(t, db)
	t.Cleanup(fix.Cleanup)
	other := seedOrphanFixture(t, db)
	t.Cleanup(other.Cleanup)
	counter := &adoptCounter{}
	counter.wire(events)
	for _, kind := range []string{"foreign parent", "foreign child", "domain over subdomain", "duplicate subdomain", "subdomain over domain", "deleted parent"} {
		t.Run(kind, func(t *testing.T) {
			name := "conflict-" + uuid.NewString()[:8] + ".test"
			parent := &models.Domain{AccountID: fix.AccountID, Name: name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
			resourceType, resourceID, want := "domain", name, "domain_owned_by_another_account"
			switch kind {
			case "foreign parent":
				parent.AccountID = other.AccountID
				resourceID = "www." + name
			case "foreign child":
				parent.AccountID = other.AccountID
				parent.Name = "www." + name
			case "deleted parent":
				parent.Status = models.DomainStatusDeleted
				resourceType, resourceID, want = "subdomain", "www."+name, "parent_domain_not_adopted"
			}
			require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), parent))
			switch kind {
			case "domain over subdomain", "duplicate subdomain":
				require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), &models.Subdomain{
					DomainID: parent.ID, AccountID: fix.AccountID, Prefix: "www", Status: models.DomainStatusActive,
				}))
				// The owner check treats domains and subdomains as one namespace
				// (they share vhost paths), so the tenant's own subdomain answers
				// before name admission runs.
				resourceID, want = "www."+name, "domain_already_adopted"
				if kind == "duplicate subdomain" {
					resourceType, want = "subdomain", "subdomain_already_adopted"
				}
			case "subdomain over domain":
				require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), &models.Domain{
					AccountID: fix.AccountID, Name: "www." + name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive,
				}))
				resourceType, resourceID, want = "subdomain", "www."+name, "subdomain_already_adopted"
			}
			seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, resourceType, resourceID)
			req := httptest.NewRequest("POST", "/fleet/orphans/adopt", adoptBody(t, map[string]string{
				"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
				"resource_type": resourceType, "resource_id": resourceID,
				"document_root": "/home/" + fix.Username + "/public_html",
			}))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, 409, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), want)
			var adopted int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM node_events WHERE node_id=$1 AND event_type='orphan_adopted' AND resource_id=$2`, fix.NodeID, resourceID).Scan(&adopted))
			require.Zero(t, adopted)
			counter.assertAllZero(t)
		})
	}
}

func TestAdoptOrphan_CrossAccountConflict_Returns409WithOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	owner := seedOrphanFixture(t, db)
	defer owner.Cleanup()
	other := seedOrphanFixture(t, db)
	defer other.Cleanup()

	domainName := "cross-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, owner.NodeID, owner.AccountID, "domain", domainName)

	// Account A claims the name first.
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       owner.NodeID.String(),
			"tenant_id":     owner.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 201, rec.Code, rec.Body.String())

	// Account B tries to adopt the same global name → 409 with
	// the owning account_id leaked in the message so an operator
	// can dig into the cross-account drift instead of seeing a
	// generic 500.
	seedOrphanDetectedEvent(t, db, other.NodeID, other.AccountID, "domain", domainName)
	req2 := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       other.NodeID.String(),
			"tenant_id":     other.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
		}))
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)

	assert.Equal(t, 409, rec2.Code, rec2.Body.String())
	body := rec2.Body.String()
	assert.Contains(t, body, "domain_owned_by_account")
	assert.Contains(t, body, owner.AccountID.String())
}

func TestAdoptOrphan_TenantNotFound_Returns404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     uuid.NewString(),
			"resource_type": "domain",
			"resource_id":   "ghost-" + uuid.NewString()[:8] + ".test",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 404, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "tenant_not_found")
}

func TestAdoptOrphan_UnsupportedResourceTypes_Return400(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	// Tenant adoption stays out of scope (full account creation, not
	// a row insert). Unknown types still 400 with a generic
	// "unsupported" so a typo doesn't silently land. The other five
	// (domain/subdomain/database/email/email_forwarder) all adopt
	// cleanly via the per-type helpers — covered by the per-type
	// tests below.
	cases := []struct {
		resourceType string
		wantSubstr   string
	}{
		{"tenant", "adoption_unsupported_for_tenant"},
		{"banana", "unsupported"},
	}
	for _, c := range cases {
		t.Run(c.resourceType, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
				adoptBody(t, map[string]string{
					"node_id":       fix.NodeID.String(),
					"tenant_id":     fix.AccountID.String(),
					"resource_type": c.resourceType,
					"resource_id":   "x",
				}))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, 400, rec.Code, rec.Body.String())
			assert.Contains(t, strings.ToLower(rec.Body.String()), c.wantSubstr)
		})
	}
}

// adoptParentDomain inserts a panel domain row directly so the
// subdomain/email/forwarder adoption tests have a parent to point at.
// Bypasses the event bus the same way real adoption does — the
// adopt handler under test is allowed to assume the parent already
// exists, so the test fixture mirrors that.
func adoptParentDomain(t *testing.T, db *sql.DB, accountID uuid.UUID, name string) {
	t.Helper()
	dom := &models.Domain{
		AccountID:    accountID,
		Name:         name,
		Type:         models.DomainTypeAddon,
		DocumentRoot: "/home/test/" + name,
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(context.Background(), dom))
}

// Note on agent-fetch testability: the handler-owned
// ApplyChangePusher constructs its own gRPC dial inline, so per-type
// adoption tests can't inject a stub agent. The seeded fleet node's
// AgentURL points at 127.0.0.1:0 (won't accept connections), so any
// flow that requires a live GetResource call surfaces the
// agent-unreachable / agent-not-found branches in tests. Happy-path
// coverage for database/email/email_forwarder lands at the helper
// level (per-type helpers are pure once the repo + GetResource are
// supplied).

func TestAdoptOrphan_Subdomain_HappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	parentName := "parent-" + uuid.NewString()[:8] + ".test"
	adoptParentDomain(t, db, fix.AccountID, parentName)

	subFQDN := "blog." + parentName
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "subdomain", subFQDN)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "subdomain",
			"resource_id":   subFQDN,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 201, rec.Code, rec.Body.String())

	// Subdomain row landed with prefix derived from FQDN, parent
	// resolved by name, and a docroot inferred from the parent
	// (since the agent is unreachable in this test setup).
	subs, err := repo.NewSubdomainRepo(db).ListByDomain(context.Background(),
		mustFindDomainByName(t, db, parentName).ID)
	require.NoError(t, err)
	require.Len(t, subs, 1)
	assert.Equal(t, "blog", subs[0].Prefix)
	assert.Contains(t, subs[0].DocumentRoot, "/blog")
}

func TestAdoptOrphan_Subdomain_ParentMissing_Returns409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	subFQDN := "blog.notadopted-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "subdomain", subFQDN)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "subdomain",
			"resource_id":   subFQDN,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "parent_domain_not_adopted")
}

func TestAdoptOrphan_Subdomain_ParentOwnedByOtherAccount_Returns409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	owner := seedOrphanFixture(t, db)
	defer owner.Cleanup()
	other := seedOrphanFixture(t, db)
	defer other.Cleanup()

	parentName := "shared-" + uuid.NewString()[:8] + ".test"
	adoptParentDomain(t, db, owner.AccountID, parentName)

	subFQDN := "blog." + parentName
	seedOrphanDetectedEvent(t, db, other.NodeID, other.AccountID, "subdomain", subFQDN)

	// Other account tries to adopt a subdomain of a domain owned
	// by the first account. Cross-account drift — surface 409.
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       other.NodeID.String(),
			"tenant_id":     other.AccountID.String(),
			"resource_type": "subdomain",
			"resource_id":   subFQDN,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "parent_domain_owned_by_account")
	assert.Contains(t, rec.Body.String(), owner.AccountID.String())
}

func TestAdoptOrphan_Email_ParentMissing_Returns409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	addr := "alice@orphan-domain-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "email", addr)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "email",
			"resource_id":   addr,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "parent_domain_not_adopted")
}

func TestAdoptOrphan_EmailForwarder_ParentMissing_Returns409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	source := "info@orphan-fwd-" + uuid.NewString()[:8] + ".test:someone@example.org"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "email_forwarder", source)

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "email_forwarder",
			"resource_id":   source,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "parent_domain_not_adopted")
}

func TestAdoptOrphan_MailRequiresCanonicalActiveParent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	fix := seedOrphanFixture(t, db)
	t.Cleanup(fix.Cleanup)
	other := seedOrphanFixture(t, db)
	t.Cleanup(other.Cleanup)

	for _, tc := range []struct {
		name, status string
		foreign      bool
		want         int
		message      string
	}{
		{"mixed case", "active", false, 502, "agent_unreachable"},
		{"deleted", "deleted", false, 409, "parent_domain_not_adopted"},
		{"foreign variant", "active", true, 409, "parent_domain_owned_by_account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "adopt-" + uuid.NewString()[:8] + ".test"
			storedName := name
			if tc.name == "mixed case" {
				storedName = strings.ToUpper(name)
			}
			parent := &models.Domain{AccountID: fix.AccountID, Name: storedName, Type: models.DomainTypeAddon, Status: tc.status}
			require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), parent))
			if tc.foreign {
				// Legacy whitespace aliases survive the case-only unique index.
				// Seed directly because current admission refuses new aliases.
				_, err := db.Exec(`INSERT INTO domains (account_id, name, type, status, document_root)
					VALUES ($1, $2, 'addon', 'active', 'public_html')`, other.AccountID, "\t"+strings.ToUpper(name)+" ")
				require.NoError(t, err)
			}
			for _, resource := range []struct{ kind, source string }{
				{"email", "alice@" + name},
				{"email_forwarder", "sales@" + name + ":someone@example.org"},
				{"email_forwarder", "@" + name + ":someone@example.org"},
			} {
				seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, resource.kind, resource.source)
				req := httptest.NewRequest("POST", "/fleet/orphans/adopt", adoptBody(t, map[string]string{
					"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
					"resource_type": resource.kind, "resource_id": resource.source,
				}))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				assert.Equal(t, tc.want, rec.Code, "%s: %s", resource.source, rec.Body.String())
				assert.Contains(t, rec.Body.String(), tc.message)
			}
		})
	}
}

func TestAdoptOrphan_Database_AgentUnreachable_Returns502(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	// Database adoption requires the agent to supply engine + username.
	// The seeded fleet node has agent_url=127.0.0.1:0 which won't
	// accept connections, so this exercises the agent-unreachable
	// branch — adoption refuses cleanly with 502 instead of synthesising
	// a half-populated row.
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "database", "ghost_db")
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "database",
			"resource_id":   "ghost_db",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 502, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "agent_unreachable")
}

func TestAdoptOrphan_Database_RequiresEngineBeforeNameCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	// "mysql" is safe on PostgreSQL. Without the agent's engine record,
	// adoption must fail closed instead of classifying the name as reserved.
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "database", "mysql")
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "database",
			"resource_id":   "mysql",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 502, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "agent_unreachable")
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM databases WHERE account_id = $1 AND name = 'mysql'`, fix.AccountID).Scan(&n))
	assert.Zero(t, n)
}

func TestDeleteOrphan_RequiresUnresolvedDetectedEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	req := httptest.NewRequest("POST", "/fleet/orphans/delete",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   "not-in-feed.example",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "orphan_event_not_found")
}

func TestAdoptOrphan_RequiresUnresolvedDetectedEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   "not-in-feed.example",
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "orphan_event_not_found")
}

func mustFindDomainByName(t *testing.T, db *sql.DB, name string) *models.Domain {
	t.Helper()
	d, err := repo.NewDomainRepo(db).FindByName(context.Background(), name)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func TestAdoptOrphan_ResolvesOriginatingEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	domainName := "resolve-" + uuid.NewString()[:8] + ".test"

	events := repo.NewNodeEventRepo(db)
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", domainName)

	// Confirm it appears in the unresolved feed.
	pre, _, err := events.ListFiltered(context.Background(), repo.EventFilter{
		NodeID: fix.NodeID, EventType: "orphan_detected",
		Limit: 10, UnresolvedOnly: true,
	})
	require.NoError(t, err)
	require.Len(t, pre, 1)
	require.Nil(t, pre[0].ResolvedAt)

	// Adopt.
	req := httptest.NewRequest("POST", "/fleet/orphans/adopt",
		adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   domainName,
		}))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 201, rec.Code, rec.Body.String())

	// Event drops out of the unresolved feed but stays in the audit
	// log (resolved_at is set, not deleted).
	post, _, err := events.ListFiltered(context.Background(), repo.EventFilter{
		NodeID: fix.NodeID, EventType: "orphan_detected",
		Limit: 10, UnresolvedOnly: true,
	})
	require.NoError(t, err)
	assert.Empty(t, post, "resolved orphan_detected must not appear in unresolved feed")

	all, _, err := events.ListFiltered(context.Background(), repo.EventFilter{
		NodeID: fix.NodeID, EventType: "orphan_detected", Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NotNil(t, all[0].ResolvedAt, "resolved_at must be stamped")
}

func postOrphanAction(t *testing.T, router http.Handler, token, action string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/fleet/orphans/"+action, adoptBody(t, body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// panelOwnedResources creates one live panel row of every resource kind the
// agent reports for accountID and returns the (resource_type, resource_id)
// pairs the agent would list them under.
func panelOwnedResources(t *testing.T, db *sql.DB, accountID uuid.UUID) map[string]string {
	t.Helper()
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	domainName := "owned-" + suffix + ".test"
	dom := &models.Domain{
		AccountID:    accountID,
		Name:         domainName,
		Type:         models.DomainTypeAddon,
		DocumentRoot: "/home/test/" + domainName,
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(ctx, dom))
	require.NoError(t, repo.NewSubdomainRepo(db).Create(ctx, &models.Subdomain{
		DomainID: dom.ID, AccountID: accountID, Prefix: "blog",
		DocumentRoot: "public_html/blog", Status: models.DomainStatusActive,
	}))
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(ctx, &models.EmailAccount{
		AccountID: accountID, DomainID: dom.ID, LocalPart: "alice",
		PasswordHash: "x", QuotaMB: 100, Status: models.EmailStatusActive,
	}))
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(ctx, &models.EmailForwarder{
		AccountID: accountID, DomainID: dom.ID,
		Source: "info@" + domainName, Destination: "someone@example.org",
	}))
	database := &models.Database{AccountID: accountID, Name: "owned_db_" + suffix, Engine: "mariadb", Username: "owned_o_" + suffix}
	require.NoError(t, repo.NewDatabaseRepo(db).Create(ctx, database))
	dbUser := &models.DatabaseUser{AccountID: accountID, Engine: "mariadb", Username: "owned_u_" + suffix}
	require.NoError(t, repo.NewDatabaseUserRepo(db).Create(ctx, dbUser))
	job := &models.CronJob{AccountID: accountID, Schedule: "@daily", Command: "true", Enabled: true}
	require.NoError(t, repo.NewCronJobRepo(db).Create(ctx, job))

	return map[string]string{
		"domain":          domainName,
		"subdomain":       "blog." + domainName,
		"email":           "alice@" + domainName,
		"email_forwarder": "info@" + domainName + ":someone@example.org",
		"database":        database.Name,
		"database_user":   "mariadb:" + dbUser.Username,
		"cron_job":        job.ID.String(),
	}
}

// TestDeleteOrphan_RefusesPanelOwnedResource is the guard against the
// scanner's old false positives turning into data loss: when a live panel row
// owns the resource, the DELETE must never reach the agent.
func TestDeleteOrphan_RefusesPanelOwnedResource(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	for resourceType, resourceID := range panelOwnedResources(t, db, fix.AccountID) {
		t.Run(resourceType, func(t *testing.T) {
			seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, resourceType, resourceID)
			rec := postOrphanAction(t, router, token, "delete", map[string]string{
				"node_id":       fix.NodeID.String(),
				"tenant_id":     fix.AccountID.String(),
				"resource_type": resourceType,
				"resource_id":   resourceID,
			})
			assert.Equal(t, 409, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "resource_owned_by_panel")
		})
	}
}

// TestDeleteOrphan_RefusesResourceOwnedByAnotherAccount covers a copy the
// agent holds under the wrong tenant: the name still belongs to a live panel
// row, and a DELETE would remove the artifacts that row relies on.
func TestDeleteOrphan_RefusesResourceOwnedByAnotherAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	stray := seedOrphanFixture(t, db)
	defer stray.Cleanup()
	owner := seedOrphanFixture(t, db)
	defer owner.Cleanup()

	owned := panelOwnedResources(t, db, owner.AccountID)
	seedOrphanDetectedEvent(t, db, stray.NodeID, stray.AccountID, "database", owned["database"])
	rec := postOrphanAction(t, router, token, "delete", map[string]string{
		"node_id":       stray.NodeID.String(),
		"tenant_id":     stray.AccountID.String(),
		"resource_type": "database",
		"resource_id":   owned["database"],
	})
	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "resource_owned_by_panel")
}

// TestAdoptOrphan_RefusesTenantHomedOnAnotherNode proves an orphan_detected
// row from one node cannot attach panel rows to a tenant placed on another
// node, even when the row names that tenant.
func TestAdoptOrphan_RefusesTenantHomedOnAnotherNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()
	otherNode, otherCleanup := seedFleetNode(t, db, nil)
	defer otherCleanup()

	domainName := "foreign-" + uuid.NewString()[:8] + ".test"
	seedOrphanDetectedEvent(t, db, otherNode, fix.AccountID, "domain", domainName)
	rec := postOrphanAction(t, router, token, "adopt", map[string]string{
		"node_id":       otherNode.String(),
		"tenant_id":     fix.AccountID.String(),
		"resource_type": "domain",
		"resource_id":   domainName,
	})
	assert.Equal(t, 409, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "tenant_not_homed_on_node")

	d, err := repo.NewDomainRepo(db).FindByName(context.Background(), domainName)
	require.NoError(t, err)
	assert.Nil(t, d, "a refused adoption must not create the panel row")
}
