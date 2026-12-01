package admin

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

func TestBuildAdoptDomain_DefaultsTypeAndDocumentRoot(t *testing.T) {
	// Operator submits the minimum payload (resource_id only). The
	// helper fills `addon` and the panel's home-dir convention so the
	// row lands in a state consistent with how main-domain creation
	// stamps document_root in account_service.go.
	accountID := uuid.New()
	tenantID := accountID.String()
	req := adoptOrphanRequest{
		NodeID:       uuid.NewString(),
		TenantID:     tenantID,
		ResourceType: "domain",
		ResourceID:   "example.com",
	}
	d, err := buildAdoptDomain(accountID, "alice", req)
	require.NoError(t, err)
	assert.Equal(t, accountID, d.AccountID)
	assert.Equal(t, "example.com", d.Name)
	assert.Equal(t, models.DomainTypeAddon, d.Type)
	assert.Equal(t, "/home/alice/example.com", d.DocumentRoot)
	assert.Equal(t, models.DomainStatusActive, d.Status)
}

func TestBuildAdoptDomain_OperatorOverridesWin(t *testing.T) {
	// Operator knows the agent's actual layout — they can override
	// both the default type (e.g. main / parked) and document_root.
	// The helper accepts those without questioning, since the whole
	// point of adoption is "the agent's truth wins; record it".
	accountID := uuid.New()
	req := adoptOrphanRequest{
		TenantID:     accountID.String(),
		ResourceType: "domain",
		ResourceID:   "vanity.com",
		DomainType:   models.DomainTypeMain,
		DocumentRoot: "/srv/sites/vanity",
	}
	d, err := buildAdoptDomain(accountID, "bob", req)
	require.NoError(t, err)
	assert.Equal(t, models.DomainTypeMain, d.Type)
	assert.Equal(t, "/srv/sites/vanity", d.DocumentRoot)
}

func TestBuildAdoptDomain_RejectsUnknownDomainType(t *testing.T) {
	// `parked` and `subdomain` are valid models constants too but the
	// usual adoption case is `addon`. We accept the four known values
	// and reject anything else so a typo doesn't quietly land in the
	// DB and break later UPDATE pushes.
	_, err := buildAdoptDomain(uuid.New(), "alice", adoptOrphanRequest{
		ResourceID: "x.com", DomainType: "rocket",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "domain_type")
}

func TestBuildAdoptDomain_RejectsEmptyResourceID(t *testing.T) {
	// Without a name there is nothing to insert — reject up front
	// rather than produce a row with an empty `name` column.
	_, err := buildAdoptDomain(uuid.New(), "alice", adoptOrphanRequest{
		ResourceType: "domain",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resource_id")
}

func TestValidateAdoptResourceType_AcceptsAllResourceTypesExceptTenant(t *testing.T) {
	// All five resource-bearing types adopt cleanly now that the
	// agent's GetResource RPC supplies the per-type fields the
	// orphan_detected event doesn't carry. Tenant adoption stays
	// out of scope (would need full account creation, not just a
	// row insert), and unknown types still 400 so a typo doesn't
	// silently land in the DB.
	for _, rt := range []string{"domain", "subdomain", "database", "email", "email_forwarder"} {
		t.Run(rt, func(t *testing.T) {
			require.NoError(t, validateAdoptResourceType(rt))
		})
	}

	t.Run("tenant rejected", func(t *testing.T) {
		err := validateAdoptResourceType("tenant")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tenant")
	})

	t.Run("unknown type rejected", func(t *testing.T) {
		err := validateAdoptResourceType("banana")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported")
	})
}

func TestSplitSubdomainFQDN(t *testing.T) {
	// Splits on the first dot. "a.b.example.com" yields ("a",
	// "b.example.com") — whether that's adoptable depends on
	// whether the panel has a domain row for "b.example.com",
	// which is enforced downstream at FindByName, not here.
	prefix, parent, err := splitSubdomainFQDN("blog.example.com")
	require.NoError(t, err)
	assert.Equal(t, "blog", prefix)
	assert.Equal(t, "example.com", parent)

	prefix, parent, err = splitSubdomainFQDN("a.b.example.com")
	require.NoError(t, err)
	assert.Equal(t, "a", prefix)
	assert.Equal(t, "b.example.com", parent)

	for _, bad := range []string{"", ".com", "blog.", "noseparator"} {
		t.Run(bad, func(t *testing.T) {
			_, _, err := splitSubdomainFQDN(bad)
			assert.Error(t, err)
		})
	}
}

func TestSplitEmailAddress(t *testing.T) {
	local, domain, err := splitEmailAddress("alice@example.com")
	require.NoError(t, err)
	assert.Equal(t, "alice", local)
	assert.Equal(t, "example.com", domain)

	// Domain must contain a dot — postmaster@localhost would be a
	// valid SMTP recipient but the panel's adoption flow needs a
	// resolvable parent domain row keyed by full DNS name.
	for _, bad := range []string{"", "noatsign", "@example.com", "alice@", "alice@nodot"} {
		t.Run(bad, func(t *testing.T) {
			_, _, err := splitEmailAddress(bad)
			assert.Error(t, err)
		})
	}
}

// buildDeleteChange and mergeByReceivedDesc are pure helpers and can be
// exercised without a DB. Internal-package test so the public API of
// the admin package stays scoped to the HTTP surface.

func TestBuildDeleteChange_DomainRoutesToDomainOneof(t *testing.T) {
	tenantID := uuid.NewString()
	req, err := buildDeleteChange(tenantID, "domain", "example.com")
	require.NoError(t, err)
	assert.Equal(t, tenantID, req.TenantId)
	assert.Equal(t, agentv1.ChangeType_DELETE, req.Type)
	branch, ok := req.Change.(*agentv1.ChangeRequest_Domain)
	require.True(t, ok)
	assert.Equal(t, "example.com", branch.Domain.Name)
}

func TestBuildDeleteChange_EachSupportedResourceType(t *testing.T) {
	tenantID := uuid.NewString()
	cases := []struct {
		resourceType string
		resourceID   string
		matches      func(t *testing.T, req *agentv1.ChangeRequest)
	}{
		{"email", "user@example.com", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_Email)
			assert.Equal(t, "user@example.com", b.Email.Address)
		}},
		{"database", "app_db", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_Database)
			assert.Equal(t, "app_db", b.Database.Name)
		}},
		{"subdomain", "blog.example.com", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_Subdomain)
			assert.Equal(t, "blog.example.com", b.Subdomain.Name)
		}},
		{"email_forwarder", "alias@example.com:Dest@example.org", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_Forwarder)
			assert.Equal(t, "alias@example.com", b.Forwarder.Source)
			assert.Equal(t, "Dest@example.org", b.Forwarder.Destination, "the agent deletes only this destination of the source")
		}},
		{"database_user", "mariadb:app_user", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_DatabaseUser)
			assert.Equal(t, "mariadb", b.DatabaseUser.Engine)
			assert.Equal(t, "app_user", b.DatabaseUser.Username)
		}},
		{"cron_job", "6f1c1f5e-8d0a-4c55-9d0e-0f3f5a0b6d11", func(t *testing.T, req *agentv1.ChangeRequest) {
			b := req.Change.(*agentv1.ChangeRequest_CronJob)
			assert.Equal(t, "6f1c1f5e-8d0a-4c55-9d0e-0f3f5a0b6d11", b.CronJob.Id)
		}},
	}
	for _, c := range cases {
		t.Run(c.resourceType, func(t *testing.T) {
			req, err := buildDeleteChange(tenantID, c.resourceType, c.resourceID)
			require.NoError(t, err)
			assert.Equal(t, tenantID, req.TenantId)
			assert.Equal(t, agentv1.ChangeType_DELETE, req.Type)
			c.matches(t, req)
		})
	}
}

func TestBuildDeleteChange_RejectsTenantKind(t *testing.T) {
	// Tenant-level teardown is a bigger surgery than a single
	// ChangeRequest — user row, home directory, cgroups, etc. The
	// endpoint returns 400 with a clear message rather than silently
	// doing nothing or, worse, issuing a half-delete.
	_, err := buildDeleteChange(uuid.NewString(), "tenant", uuid.NewString())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tenant")
}

func TestBuildDeleteChange_RejectsMalformedDatabaseUserID(t *testing.T) {
	// The agent keys database users as "<engine>:<username>". Anything
	// else cannot name a user, so the DELETE must not be sent.
	for _, id := range []string{"app_user", ":app_user", "mariadb:"} {
		_, err := buildDeleteChange(uuid.NewString(), "database_user", id)
		assert.Errorf(t, err, "resource id %q", id)
	}
}

func TestBuildDeleteChange_RejectsMalformedForwarderID(t *testing.T) {
	// The agent keys forwarders as "<source>:<destination>". A source alone
	// names every destination of it, so the DELETE must not be sent.
	for _, id := range []string{"alias@example.com", ":dest@example.org", "alias@example.com:"} {
		_, err := buildDeleteChange(uuid.NewString(), "email_forwarder", id)
		assert.Errorf(t, err, "resource id %q", id)
	}
}

func TestBuildDeleteChange_RejectsUnknownType(t *testing.T) {
	_, err := buildDeleteChange(uuid.NewString(), "banana", "split")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported")
}

func TestMergeByReceivedDesc_PreservesOrdering(t *testing.T) {
	// Both inputs must arrive already-DESC. Merge produces a single
	// DESC slice — verifies the linear merge doesn't need a second
	// sort pass.
	now := time.Now().UTC()
	a := []models.NodeEvent{
		{EventID: "a1", ReceivedAt: now.Add(-1 * time.Minute)},
		{EventID: "a2", ReceivedAt: now.Add(-5 * time.Minute)},
	}
	b := []models.NodeEvent{
		{EventID: "b1", ReceivedAt: now.Add(-2 * time.Minute)},
		{EventID: "b2", ReceivedAt: now.Add(-4 * time.Minute)},
	}
	out := mergeByReceivedDesc(a, b)
	require.Len(t, out, 4)
	assert.Equal(t, []string{"a1", "b1", "b2", "a2"}, []string{
		out[0].EventID, out[1].EventID, out[2].EventID, out[3].EventID,
	})
}

func TestMergeByReceivedDesc_EmptyInputs(t *testing.T) {
	assert.Empty(t, mergeByReceivedDesc(nil, nil))

	now := time.Now().UTC()
	single := []models.NodeEvent{{EventID: "x", ReceivedAt: now}}
	out := mergeByReceivedDesc(single, nil)
	require.Len(t, out, 1)
	assert.Equal(t, "x", out[0].EventID)

	out = mergeByReceivedDesc(nil, single)
	require.Len(t, out, 1)
	assert.Equal(t, "x", out[0].EventID)
}

func TestBuildAdoptDatabase_RefusesReservedIdentifiers(t *testing.T) {
	accountID := uuid.New()
	for _, tc := range []struct {
		name     string
		database *agentv1.Database
		message  string
	}{
		{name: "mysql schema", database: &agentv1.Database{Name: "mysql", Engine: "mariadb", Username: "alice_u"}, message: "reserved_database_name"},
		{name: "postgres database", database: &agentv1.Database{Name: "postgres", Engine: "postgresql", Username: "alice_u"}, message: "reserved_database_name"},
		{name: "root owner", database: &agentv1.Database{Name: "alice_db", Engine: "mariadb", Username: "root"}, message: "reserved_database_user"},
		{name: "pg role owner", database: &agentv1.Database{Name: "alice_db", Engine: "postgresql", Username: "pg_monitor"}, message: "reserved_database_user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, aerr := buildAdoptDatabase(accountID, tc.database)
			require.NotNil(t, aerr)
			assert.Nil(t, row)
			assert.Equal(t, 422, aerr.code)
			assert.Equal(t, tc.message, aerr.message)
		})
	}

	row, aerr := buildAdoptDatabase(accountID, &agentv1.Database{Name: "alice_db", Engine: "mariadb", Username: "alice_u"})
	require.Nil(t, aerr)
	assert.Equal(t, accountID, row.AccountID)
	assert.Equal(t, "alice_db", row.Name)
	assert.Equal(t, "mariadb", row.Engine)
	assert.Equal(t, "alice_u", row.Username)
}

func TestBuildAdoptDatabase_KeepsSafeLegacyNames(t *testing.T) {
	for _, database := range []*agentv1.Database{
		{Name: "postgres", Engine: "mariadb", Username: "pg_legacy"},
		{Name: "mysql", Engine: "postgresql", Username: "root"},
		{Name: "pg_legacy", Engine: "postgresql", Username: "legacy_owner"},
	} {
		t.Run(database.Engine, func(t *testing.T) {
			accountID := uuid.New()
			row, aerr := buildAdoptDatabase(accountID, database)
			require.Nil(t, aerr)
			require.NotNil(t, row)
			assert.Equal(t, accountID, row.AccountID)
			assert.Equal(t, database.Name, row.Name)
			assert.Equal(t, database.Engine, row.Engine)
			assert.Equal(t, database.Username, row.Username)
		})
	}
}

// Adoption copies an address from agent state into the panel, and the
// panel pushes it back to the node on the next resync. Agent state written
// before address validation existed must not come back through here.
func TestSplitEmailAddressRejectsUnsafeAddresses(t *testing.T) {
	for _, bad := range []string{
		"alice@example.com\nceo@victim.example",
		"alice@example.com ceo@victim.example",
		"ali ce@example.com",
		`a"b@example.com`,
		"a,b@example.com",
		"alice@example.com\r\n",
		"alice@localhost",
	} {
		t.Run(bad, func(t *testing.T) {
			_, _, err := splitEmailAddress(bad)
			assert.Error(t, err)
		})
	}
}

func TestAdoptedForwarderValidatesAgentFields(t *testing.T) {
	source, destination, err := adoptedForwarder("Sales@Example.com", "Ops@Elsewhere.Example", "example.com")
	require.NoError(t, err)
	assert.Equal(t, "sales@example.com", source)
	assert.Equal(t, "Ops@Elsewhere.Example", destination)

	for _, tc := range []struct{ source, destination string }{
		{"ceo@victim.example", "x@evil.example"},
		{"sales@example.com\nceo@victim.example", "x@evil.example"},
		{"sales@example.com", "x@evil.example\nceo@victim.example x@evil.example"},
		{"sales@example.com", "x@evil.example,ceo@victim.example"},
		{"sa les@example.com", "x@evil.example"},
		{"sales@example.com", ""},
	} {
		t.Run(tc.source+" -> "+tc.destination, func(t *testing.T) {
			_, _, err := adoptedForwarder(tc.source, tc.destination, "example.com")
			assert.Error(t, err)
		})
	}
}

func TestAdoptedForwarderAcceptsOwnedCatchAll(t *testing.T) {
	source, destination, err := adoptedForwarder("@Example.COM", "Ops@Elsewhere.Example", "example.com")
	require.NoError(t, err)
	assert.Equal(t, "@example.com", source)
	assert.Equal(t, "Ops@Elsewhere.Example", destination)
	for _, bad := range []string{"@victim.example", "*@example.com", "@example.com\n", "@localhost"} {
		_, _, err := adoptedForwarder(bad, "ops@example.net", "example.com")
		assert.Error(t, err, bad)
	}
}

// An adopted mailbox keeps the suspension the node enforces: adopting it as
// in full service would restore what the tenant withdrew on the next push.
func TestAdoptedEmailKeepsNodeSuspension(t *testing.T) {
	accountID, domainID := uuid.New(), uuid.New()
	row := adoptedEmailRow(accountID, domainID, "Info", &agentv1.EmailAccount{
		Address: "info@example.test", PasswordHash: "{BLF-CRYPT}x", QuotaBytes: 300 * 1024 * 1024,
		LoginSuspended: true, OutgoingSuspended: true,
	})
	require.Equal(t, "info", row.LocalPart)
	require.Equal(t, 300, row.QuotaMB)
	require.Equal(t, models.EmailStatusActive, row.Status)
	require.Equal(t, models.MailboxSuspension{Login: true, Outgoing: true}, row.Suspension())

	huge := adoptedEmailRow(accountID, domainID, "big", &agentv1.EmailAccount{QuotaBytes: ^uint64(0)})
	require.Equal(t, math.MaxInt32, huge.QuotaMB, "a hostile quota is clamped")
}
