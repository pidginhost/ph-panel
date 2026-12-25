package cpanel

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestImportedDNSOwnerIdentity(t *testing.T) {
	const zone = "xn--bcher-kva.example"
	assert.Equal(t, "_dmarc."+zone+".", service.DNSOwnerName("_dmarc。bücher。example。"))
	for _, name := range []string{"www." + zone, "www.bücher.example"} {
		_, found := matchingDNSRecord([]models.DnsRecord{{Type: "A", Name: "www", Content: "203.0.113.42"}},
			DNSRecordEntry{Zone: zone, Type: "A", Name: name, Content: "203.0.113.42"})
		assert.False(t, found, "relative owner %s must not collapse into www", name)
	}
	_, found := matchingDNSRecord([]models.DnsRecord{{Type: "A", Name: "www", Content: "203.0.113.42"}},
		DNSRecordEntry{Zone: zone, Type: "A", Name: "www.bücher.example.", Content: "203.0.113.42"})
	require.True(t, found, "an absolute owner must match its relative spelling")
	_, skip := skipImportedDNSRecord(DNSRecordEntry{Zone: zone, Type: "A", Name: "mail." + zone, Content: "203.0.113.42"})
	require.False(t, skip, "a relative child ending in the zone name is not the managed mail host")
}

func TestImporterRejectsMalformedMainDomainBeforeCanonicalizing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	for _, raw := range []string{"example.com..", "example.com。.", "example.com ."} {
		for _, apply := range []bool{false, true} {
			username := "invalid" + uuid.NewString()[:8]
			t.Cleanup(func() { cleanupTestUser(t, db, username) })
			plan := &MigrationPlan{Username: username, MainDomain: raw}
			im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
			res, err := im.Import(t.Context(), plan, ImportOptions{ResellerID: owner, NodeID: &node, Apply: apply})
			require.ErrorIs(t, err, service.ErrDomainNameInvalid, "main=%q apply=%v", raw, apply)
			require.NotNil(t, res)
			require.Nil(t, res.AccountID)
			require.Zero(t, countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, username))
			require.Equal(t, raw, plan.MainDomain)
		}
	}
}

func TestImportedDNSInternationalizedNames(t *testing.T) {
	for _, name := range []string{"mail.bücher.example.", "_dmarc.bücher.example.", "default._domainkey.bücher.example."} {
		typeName := "TXT"
		if strings.HasPrefix(name, "mail.") {
			typeName = "A"
		}
		_, skip := skipImportedDNSRecord(DNSRecordEntry{Zone: "bücher.example", Name: name, Type: typeName})
		require.True(t, skip, "managed record %s must not be imported", name)
	}
	require.Equal(t, "xn--bcher-kva", importedDNSRecordName("bücher.xn--bcher-kva.example.", "bücher.example"))
}

func TestImportedForwarderCanonicalDestination(t *testing.T) {
	for raw, want := range map[string]string{
		"Info@Example.COM.":   "Info@example.com",
		"Info@bücher.example": "Info@xn--bcher-kva.example",
	} {
		t.Run(raw, func(t *testing.T) {
			res := &ImportResult{Summary: map[string]int{}}
			_, _, destinations, ok := checkImportForwarder(res, ForwarderEntry{
				Source: "redirect@example.org", Destination: raw,
			})
			require.True(t, ok, "a destination on an admitted domain must not be skipped: %v", res.Warnings)
			require.Equal(t, []string{want}, destinations, "preserve the remote local part's case")
		})
	}
}

func TestImporterCanonicalMainDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	useFleetNameservers(t, "ns1.fleet.test")
	for _, raw := range []string{"Example.COM.", "bücher.example"} {
		t.Run(raw, func(t *testing.T) {
			raw = "Main-" + uuid.NewString()[:8] + "." + raw
			username := "canon" + uuid.NewString()[:8]
			t.Cleanup(func() { cleanupTestUser(t, db, username) })
			plan := &MigrationPlan{Username: username, MainDomain: raw,
				EmailAccounts: []EmailEntry{{Address: "info@" + raw}},
				Forwarders: []ForwarderEntry{
					{Source: "redirect@" + raw, Destination: "target@example.net"},
					{Source: "@" + raw, Destination: "catchall@example.net"},
				},
				DNSRecords: []DNSRecordEntry{
					{Zone: raw, Name: "bücher", Type: "A", Content: "203.0.113.42", TTL: 3600},
					// Absolute owners need the root dot; parsed owners are zone-relative.
					{Zone: raw, Name: "_dmarc." + strings.TrimSuffix(raw, ".") + ".", Type: "TXT", Content: "v=DMARC1; p=reject", TTL: 3600},
				},
			}
			id := uuid.New()
			opts := ImportOptions{ResellerID: owner, NodeID: &node, AccountID: &id, Apply: true}
			policy := service.NewDomainNamePolicy(db, nil)
			im := NewImporter(db, service.NewEventDispatcher(), policy)
			res, err := im.Import(t.Context(), plan, opts)
			require.NoError(t, err)
			account, err := repo.NewAccountRepo(db).FindByID(t.Context(), *res.AccountID)
			require.NoError(t, err)
			require.Equal(t, domainKey(raw), account.MainDomain)
			domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), account.ID)
			require.NoError(t, err)
			require.Len(t, domains, 1)
			require.Equal(t, domainKey(raw), domains[0].Name)
			boxes, err := repo.NewEmailAccountRepo(db).ListByDomain(t.Context(), domains[0].ID)
			require.NoError(t, err)
			require.Len(t, boxes, 1)
			require.Equal(t, "info", boxes[0].LocalPart)
			forwarders, err := repo.NewEmailForwarderRepo(db).ListByDomain(t.Context(), domains[0].ID)
			require.NoError(t, err)
			require.Len(t, forwarders, 2)
			var sources []string
			for _, forwarder := range forwarders {
				sources = append(sources, forwarder.Source)
			}
			require.ElementsMatch(t, []string{"redirect@" + domainKey(raw), "@" + domainKey(raw)}, sources)
			_, err = policy.CheckNewDomain(t.Context(), uuid.Nil, domainKey(raw))
			require.ErrorIs(t, err, service.ErrDomainNameTaken)
			_, err = im.Import(t.Context(), plan, opts)
			require.NoError(t, err, "the original plan must remain resumable")
			zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), domains[0].ID)
			require.NoError(t, err)
			require.NotNil(t, zone)
			records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zone.ID)
			require.NoError(t, err)
			var got []string
			for _, rec := range records {
				got = append(got, rec.Type+" "+rec.Name+" "+rec.Content)
			}
			// The panel's own CAA rows follow the domain's CAA setting, which is on.
			require.ElementsMatch(t, []string{
				"A xn--bcher-kva 203.0.113.42", "NS @ ns1.fleet.test.",
				`CAA @ 0 issue "letsencrypt.org"`, `CAA @ 0 issue "sectigo.com"`,
			}, got,
				"managed records stay excluded, the zone publishes the fleet nameservers, and a resume must not duplicate records")
			require.Equal(t, raw, plan.MainDomain, "the shared plan must not be mutated")
		})
	}
}

// A cPanel backup names the domains it brings along. Each one goes
// through the same admission rules as a domain added in the panel, and
// a refusal stops the import before the account exists.
func TestImporter_RefusesInadmissibleDomainNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	foreignUser := "names" + suffix
	// Stored the way a name was kept before names were canonicalised.
	foreignDomain := "Names-" + suffix + ".Example.test"
	lowerForeign := strings.ToLower(foreignDomain)
	cleanupTestUser(t, db, foreignUser)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	defer cleanupTestUser(t, db, foreignUser)
	seedImportAccount(t, ctx, db, ownerID, nodeID, foreignUser, foreignDomain)
	setLegacyImportDomainName(t, db, foreignUser, foreignDomain)

	panelHost := "panel-" + suffix + ".example.net"
	for _, tc := range []struct {
		name, main, extra string
		kind              string
		want              string
	}{
		{name: "invalid main domain", main: "bad_" + suffix + ".example.test", want: "invalid_domain_name"},
		{name: "reserved addon", extra: "printer.local", kind: DomainAddon, want: "reserved_domain_name"},
		{name: "panel hostname", extra: "shop." + panelHost, kind: DomainAddon, want: "reserved_domain_name"},
		{name: "under a foreign domain", extra: "www." + lowerForeign, kind: DomainAddon, want: "domain_owned_by_another_account"},
		{name: "case variant", extra: lowerForeign, kind: DomainAddon, want: "already belongs to account"},
		{name: "too long to serve", extra: domainnametest.OfLength("long"+suffix, 235), kind: DomainAddon, want: "domain_name_too_long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			importUser := "imp" + uuid.NewString()[:8]
			cleanupTestUser(t, db, importUser)
			defer cleanupTestUser(t, db, importUser)
			main := tc.main
			if main == "" {
				main = importUser + ".example.test"
			}
			domains := []DomainEntry{{Name: main, Type: DomainMain}}
			if tc.extra != "" {
				domains = append(domains, DomainEntry{Name: tc.extra, Type: tc.kind})
			}
			plan := &MigrationPlan{Username: importUser, MainDomain: main, Domains: domains, Warnings: []string{}}

			im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, []string{panelHost}))
			res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Import error = %v, want %q", err, tc.want)
			}
			if res == nil || res.AccountID != nil {
				t.Fatalf("the refusal must come before the account is created, result=%+v", res)
			}
			if got := countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, importUser); got != 0 {
				t.Fatalf("import user rows = %d, want 0", got)
			}
		})
	}
}

// The longest domain a zone can serve is imported.
func TestImporterAcceptsLongestZoneName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	importUser := "imp" + uuid.NewString()[:8]
	cleanupTestUser(t, db, importUser)
	defer cleanupTestUser(t, db, importUser)
	main := importUser + ".example.test"
	longest := domainnametest.OfLength("long"+importUser, 234)
	plan := &MigrationPlan{Username: importUser, MainDomain: main, Warnings: []string{},
		Domains: []DomainEntry{{Name: main, Type: DomainMain}, {Name: longest, Type: DomainAddon}}}

	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	_, err := im.Import(context.Background(), plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM domains WHERE name=$1`, longest))
}

func TestImporterPreflightRejectsCanonicalAddonConflict(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	for _, spelling := range []string{"Taken.example.", "\tTaken.example.\r\n", "bücher.example."} {
		t.Run(spelling, func(t *testing.T) {
			username := "legacy" + uuid.NewString()[:8]
			t.Cleanup(func() { cleanupTestUser(t, db, username) })
			seedImportAccount(t, t.Context(), db, owner, node, username, spelling)
			setLegacyImportDomainName(t, db, username, spelling)
			importUser := "new" + uuid.NewString()[:8]
			t.Cleanup(func() { cleanupTestUser(t, db, importUser) })
			plan := &MigrationPlan{Username: importUser, MainDomain: importUser + ".example",
				Domains: []DomainEntry{{Name: domainKey(spelling), Type: DomainAddon}},
			}
			im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
			res, err := im.Import(t.Context(), plan, ImportOptions{ResellerID: owner, NodeID: &node, Apply: true})
			require.Error(t, err)
			require.NotNil(t, res)
			require.Nil(t, res.AccountID, "all domain conflicts must be found before creating the account")
			require.Zero(t, countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, importUser))
		})
	}
}

func TestImporterAcceptsLongSubdomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	username := "imp" + uuid.NewString()[:8]
	t.Cleanup(func() { cleanupTestUser(t, db, username) })
	main := domainnametest.OfLength(username, 234)
	child := strings.Repeat("s", 18) + "." + main
	require.Len(t, child, 253)
	plan := &MigrationPlan{Username: username, MainDomain: main,
		Domains: []DomainEntry{{Name: main, Type: DomainMain}, {Name: child, Type: DomainSubdomain}}}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	for _, apply := range []bool{false, true} {
		_, err := im.Import(t.Context(), plan, ImportOptions{ResellerID: owner, NodeID: &node, Apply: apply})
		require.NoError(t, err, "apply=%v", apply)
	}
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM subdomains s JOIN domains d ON d.id=s.domain_id WHERE d.name=$1 AND s.prefix=$2`, main, strings.Repeat("s", 18)))
}

// New accounts canonicalise names; legacy fixtures must retain their old spelling.
func setLegacyImportDomainName(t *testing.T, db *sql.DB, username, name string) {
	t.Helper()
	result, err := db.Exec(`UPDATE domains SET name=$1 WHERE account_id IN
		(SELECT a.id FROM accounts a JOIN users u ON u.id=a.user_id WHERE u.username=$2)`, name, username)
	require.NoError(t, err)
	count, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestImportPublicSuffixAndStaticPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	username := "suffix" + uuid.NewString()[:6]
	opts := ImportOptions{ResellerID: owner, NodeID: &node}
	p := &MigrationPlan{Username: username, MainDomain: username + ".example.test"}
	for _, name := range []string{"co.uk", "com.ro", "github.io", "x.com.ro"} {
		p.Domains = append(p.Domains, DomainEntry{Name: name, Type: DomainAddon})
	}
	res, err := im.Import(t.Context(), p, opts)
	require.NoError(t, err)
	require.Len(t, p.Domains, 4)
	require.Equal(t, 3, res.Summary["skip"])
	for _, entry := range p.Domains[:3] {
		require.Contains(t, res.Actions, Action{Kind: "domain", Name: entry.Name, Status: "skip", Detail: "public_suffix"})
	}
	require.Contains(t, fmt.Sprint(res.Actions), "x.com.ro")
	plan := &models.Plan{Name: username, Kind: "static"}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", plan.ID); require.NoError(t, err) })
	opts.PlanID = &plan.ID
	_, err = im.Import(t.Context(), p, opts)
	require.ErrorIs(t, err, models.ErrPlanKindMismatch)
}
