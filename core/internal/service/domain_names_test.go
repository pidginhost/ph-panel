package service_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestDomainNamePolicyLegacyNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)
	_, err := f.db.Exec(`UPDATE domains SET name=name || '.' WHERE name=$1`, f.taken)
	require.NoError(t, err)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, f.taken)
	require.ErrorIs(t, err, service.ErrDomainNameTaken)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "www."+f.taken)
	require.ErrorIs(t, err, service.ErrDomainNameForeignParent)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, f.subFQDN)
	require.ErrorIs(t, err, service.ErrDomainNameTaken)

	for name, want := range map[string]error{
		"printer.local":    service.ErrDomainNameReserved,
		"bad_name.example": service.ErrDomainNameInvalid,
		"parent.example..": service.ErrDomainNameInvalid,
		"localhost":        service.ErrDomainNameReserved,
	} {
		err := f.policy.CheckNewSubdomain(t.Context(), f.owner, "www", &models.Domain{Name: name})
		require.ErrorIs(t, err, want, "legacy parent %s must not bypass validation", name)
	}
	_, err = f.db.Exec(`UPDATE nodes SET hostname=$1 WHERE hostname=$2`, "bücher.xn--p1ai.example", f.nodeHost)
	require.NoError(t, err)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "www.xn--bcher-kva.xn--p1ai.example")
	require.ErrorIs(t, err, service.ErrDomainNameReserved)
	_, err = f.db.Exec(`UPDATE whitelabel_settings SET client_hostname=$1 WHERE client_hostname=$2`, "bränd.example.", f.brand)
	require.NoError(t, err)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "www.xn--brnd-moa.example")
	require.ErrorIs(t, err, service.ErrDomainNameReserved)
	_, err = f.db.Exec(`UPDATE domains SET name=$1 WHERE name=$2`, "bücher.xn--p1ai.tenant.example.", f.taken+".")
	require.NoError(t, err)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "xn--bcher-kva.xn--p1ai.tenant.example")
	require.ErrorIs(t, err, service.ErrDomainNameTaken)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "www.xn--bcher-kva.xn--p1ai.tenant.example")
	require.ErrorIs(t, err, service.ErrDomainNameForeignParent)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "tenant.example")
	require.ErrorIs(t, err, service.ErrDomainNameForeignParent)
	_, err = f.policy.CheckNewDomain(t.Context(), f.other, "tenant.example")
	require.NoError(t, err, "a tenant may add a parent of its own hosted names")
}

type domainNameFixture struct {
	db       *sql.DB
	policy   *service.DomainNamePolicy
	owner    uuid.UUID
	other    uuid.UUID
	taken    string // hosted by other
	subFQDN  string // a subdomain of taken, hosted by other
	nodeHost string
	brand    string
	panelDom string // parent of the panel hostnames
}

func newDomainNameFixture(t *testing.T) *domainNameFixture {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	suffix := uuid.NewString()[:8]

	owner := seedBandwidthAccount(t, db, 1000, nil)
	other := seedBandwidthAccount(t, db, 1000, nil)
	taken := "taken-" + suffix + ".example.com"
	domains := repo.NewDomainRepo(db)
	dom := &models.Domain{AccountID: other, Name: taken, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, domains.Create(t.Context(), dom))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", dom.ID) })
	sub := &models.Subdomain{DomainID: dom.ID, AccountID: other, Prefix: "blog",
		DocumentRoot: "public_html/blog", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))

	nodeHost := "node-" + suffix + ".hosting.example.net"
	node := &models.Node{Name: "names-" + suffix, Hostname: nodeHost, IPAddress: "203.0.113.10",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 10,
		AgentURL: "https://agent.example.net:9443", AgentToken: "test"}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", node.ID) })

	brand := "cp-" + suffix + ".reseller.example.org"
	var resellerID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT reseller_id FROM accounts WHERE id = $1`, other).Scan(&resellerID))
	_, err := db.Exec(`INSERT INTO whitelabel_settings (user_id, brand_name, client_hostname) VALUES ($1, 'Brand', $2)`,
		resellerID, brand)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM whitelabel_settings WHERE user_id = $1", resellerID) })

	return &domainNameFixture{
		db: db,
		policy: service.NewDomainNamePolicy(db, []string{
			"panel." + suffix + ".example.net", "webmail." + suffix + ".example.net",
		}),
		owner:    owner,
		other:    other,
		taken:    taken,
		subFQDN:  "blog." + taken,
		nodeHost: nodeHost,
		brand:    brand,
		panelDom: suffix + ".example.net",
	}
}

func TestDomainNamePolicyRefusesNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)
	cases := []struct {
		name string
		want error
	}{
		{"localhost", service.ErrDomainNameReserved},
		{"printer.local", service.ErrDomainNameReserved},
		{"intranet", service.ErrDomainNameInvalid},
		{"exa_mple.com", service.ErrDomainNameInvalid},
		{"panel." + f.panelDom, service.ErrDomainNameReserved},
		{"x.panel." + f.panelDom, service.ErrDomainNameReserved},
		{"WebMail." + f.panelDom, service.ErrDomainNameReserved},
		{f.nodeHost, service.ErrDomainNameReserved},
		{"www." + f.nodeHost, service.ErrDomainNameReserved},
		{f.brand, service.ErrDomainNameReserved},
		// Case variants of a name another account hosts.
		{f.taken, service.ErrDomainNameTaken},
		{"TAKEN-" + f.taken[len("taken-"):], service.ErrDomainNameTaken},
		// A subdomain FQDN another account already serves.
		{f.subFQDN, service.ErrDomainNameTaken},
		// A name under another account's domain would put a second zone
		// for that tenant's names on the shared nameservers.
		{"www." + f.taken, service.ErrDomainNameForeignParent},
		{"Shop.Deep." + f.taken, service.ErrDomainNameForeignParent},
		// A public suffix is shared by every registrant under it: one
		// account holding it would block all other names below it.
		{"co.uk", service.ErrDomainNameReserved},
		{"COM.RO.", service.ErrDomainNameReserved},
		{"foo.ck", service.ErrDomainNameReserved},
		// Private-section suffixes too: an account holding one would
		// block every other account's names under it the same way.
		{"github.io", service.ErrDomainNameReserved},
		{"blogspot.com", service.ErrDomainNameReserved},
	}
	for _, tc := range cases {
		_, err := f.policy.CheckNewDomain(t.Context(), f.owner, tc.name)
		require.Truef(t, errors.Is(err, tc.want), "CheckNewDomain(%q) error = %v, want %v", tc.name, err, tc.want)
	}
}

func TestDomainNamePolicyAcceptsAndCanonicalises(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)

	label := uuid.NewString()[:8]
	got, err := f.policy.CheckNewDomain(t.Context(), f.owner, "  New-Site."+label+".Example.COM. ")
	require.NoError(t, err)
	require.Equal(t, "new-site."+label+".example.com", got)

	// The owner of a domain may host names under it.
	got, err = f.policy.CheckNewDomain(t.Context(), f.other, "shop."+f.taken)
	require.NoError(t, err)
	require.Equal(t, "shop."+f.taken, got)

	// A registrable name under a public suffix is an ordinary domain.
	got, err = f.policy.CheckNewDomain(t.Context(), f.owner, "site-"+label+".co.uk")
	require.NoError(t, err)
	require.Equal(t, "site-"+label+".co.uk", got)
	for _, suffix := range []string{"github.io", "example", "test", "www.ck"} {
		name := "site-" + label + "." + suffix
		got, err := f.policy.CheckNewDomain(t.Context(), f.owner, name)
		require.NoError(t, err, name)
		require.Equal(t, name, got)
	}
	// The wildcard for .ck has an exception for www.ck itself.
	got, err = f.policy.Validate(t.Context(), "WWW.CK.")
	require.NoError(t, err)
	require.Equal(t, "www.ck", got)

	// The panel's parent domain is not the panel's own hostname.
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, f.panelDom)
	require.NoError(t, err)
}

// A new account's main domain is checked before the account exists, so
// every existing hosted name counts as someone else's.
func TestDomainNamePolicyNewAccountTreatsEveryDomainAsForeign(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)

	_, err := f.policy.CheckNewDomain(t.Context(), uuid.Nil, "shop."+f.taken)
	require.ErrorIs(t, err, service.ErrDomainNameForeignParent)
}

func TestDomainNamePolicyCheckNewSubdomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)
	domains := repo.NewDomainRepo(f.db)
	parentName := "parent-" + uuid.NewString()[:8] + ".example.com"
	parent := &models.Domain{AccountID: f.owner, Name: parentName, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, domains.Create(t.Context(), parent))
	t.Cleanup(func() { _, _ = f.db.Exec("DELETE FROM domains WHERE id = $1", parent.ID) })
	clash := &models.Domain{AccountID: f.other, Name: "shop." + parentName, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	// This overlap can exist in legacy data, but current writers reject it.
	require.NoError(t, f.db.QueryRow(`INSERT INTO domains (account_id, name, type, document_root, status)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, clash.AccountID, clash.Name, clash.Type,
		clash.DocumentRoot, clash.Status).Scan(&clash.ID))
	t.Cleanup(func() { _, _ = f.db.Exec("DELETE FROM domains WHERE id = $1", clash.ID) })

	require.NoError(t, f.policy.CheckNewSubdomain(t.Context(), f.owner, "blog", parent))
	require.ErrorIs(t, f.policy.CheckNewSubdomain(t.Context(), f.owner, "shop", parent), service.ErrDomainNameTaken)
}

func TestDomainNamePolicyZoneNameLength(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)
	suffix := uuid.NewString()[:8]
	_, err := f.policy.CheckNewDomain(t.Context(), f.owner, domainnametest.OfLength("long-"+suffix, 235))
	require.ErrorIs(t, err, service.ErrDomainNameTooLong)
	status, code := service.DomainNameErrorResponse(err)
	require.Equal(t, 422, status)
	require.Equal(t, "domain_name_too_long", code)

	longest := domainnametest.OfLength("Longest-"+suffix, 234)
	name, err := f.policy.CheckNewDomain(t.Context(), f.owner, longest)
	require.NoError(t, err)
	require.Equal(t, strings.ToLower(longest), name)
	// A subdomain lives in its parent's zone; only zones are capped.
	require.NoError(t, f.policy.CheckNewSubdomain(t.Context(), f.owner, "www", &models.Domain{Name: longest}))
}

// The panel's, the nodes', the brands' and the fleet nameservers' own names
// and their parents are the operator's: a tenant may host them, but only the
// owner can verify that it owns them. The nameserver names themselves, and
// names under them, cannot be hosted at all.
func TestDomainNamePolicyOperatorReserved(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDomainNameFixture(t)
	label := uuid.NewString()[:8]
	nsParent := "dns-" + label + ".example.org"
	useFleetNameservers(t, "ns1."+nsParent, "ns2."+nsParent)

	for _, name := range []string{
		"ns1." + nsParent, "www.ns2." + nsParent, "NS1." + strings.ToUpper(nsParent),
	} {
		_, err := f.policy.CheckNewDomain(t.Context(), f.owner, name)
		require.ErrorIs(t, err, service.ErrDomainNameReserved, name)
	}

	for name, want := range map[string]bool{
		f.panelDom:                        true,
		"Example.NET":                     true,
		"hosting.example.net":             true,
		f.nodeHost:                        true,
		"reseller.example.org":            true,
		nsParent:                          true,
		"ns1." + nsParent + ".":           true,
		"other-" + label + ".example.net": false,
		"shop." + f.panelDom:              false,
		"free-" + label + ".example.com":  false,
	} {
		got, err := f.policy.OperatorReserved(t.Context(), name)
		require.NoError(t, err)
		require.Equal(t, want, got, name)
	}

	// Without fleet nameservers nothing is refused or reserved for them.
	useFleetNameservers(t)
	got, err := f.policy.OperatorReserved(t.Context(), nsParent)
	require.NoError(t, err)
	require.False(t, got)
	_, err = f.policy.CheckNewDomain(t.Context(), f.owner, "ns1."+nsParent)
	require.NoError(t, err)
}
