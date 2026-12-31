package cpanel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func openImportTestDB(t *testing.T) *sql.DB {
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
	return db
}

// cleanupJdoe removes everything the sample archive's account would
// create so the username-exists guard never trips on a stale run.
func cleanupJdoe(t *testing.T, db *sql.DB) {
	t.Helper()
	cleanupTestUser(t, db, "jdoe")
	releaseSampleDomain(t, db)
}

// releaseSampleDomain frees the sample archive's example.com for the
// import. Tests in other packages share this database and leave accounts
// holding names under example.com, and an account may not take a parent
// of another account's domain.
func releaseSampleDomain(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`UPDATE domains SET status = 'deleted', updated_at = NOW()
		WHERE status <> 'deleted' AND (lower(name) = 'example.com' OR lower(name) LIKE '%.example.com')`); err != nil {
		t.Fatalf("release example.com: %v", err)
	}
}

func cleanupTestUser(t *testing.T, db *sql.DB, username string) {
	t.Helper()
	_, _ = db.Exec(`DELETE FROM accounts WHERE user_id IN (SELECT id FROM users WHERE username=$1)`, username)
	_, _ = db.Exec(`DELETE FROM users WHERE username=$1`, username)
}

func seedImportOwnerAndNode(t *testing.T, db *sql.DB) (ownerID, nodeID uuid.UUID, cleanup func()) {
	t.Helper()
	ownerID = uuid.New()
	nodeID = uuid.New()
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "imp-owner-"+uuid.NewString()[:8], "imp-"+uuid.NewString()[:8]+"@imp.test"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, 'imp-host', '10.0.0.9', 'all_in_one', 'active', 1000, 'https://127.0.0.1:0', 'x')`,
		nodeID, "imp-node-"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	return ownerID, nodeID, func() {
		cleanupJdoe(t, db)
		_, _ = db.Exec(`DELETE FROM users WHERE id=$1`, ownerID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id=$1`, nodeID)
	}
}

// useFleetNameservers stores names as the committed fleet nameserver
// setting for the rest of the test and restores the previous value
// afterwards. No names leaves the setting unset. It uses its own
// connection so the restore still runs after the test closes its own.
func useFleetNameservers(t *testing.T, names ...string) {
	t.Helper()
	db := openImportTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	key := service.FleetNameserversKey
	var prev sql.NullString
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, key).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read %s: %v", key, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key)
		if prev.Valid {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, key, prev.String)
		}
	})
	_, err = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key)
	require.NoError(t, err)
	if len(names) == 0 {
		return
	}
	entries := make([]service.FleetNameserver, len(names))
	for i, n := range names {
		entries[i] = service.FleetNameserver{Name: n, NodeID: uuid.New()}
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "entries": entries})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, key, string(raw))
	require.NoError(t, err)
}

func TestImporter_ApplyCreatesResources(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	if res.AccountID == nil {
		t.Fatal("expected account id set")
	}
	accountID := *res.AccountID

	// Account + main domain.
	if got := countRows(t, db, `SELECT count(*) FROM accounts WHERE id=$1`, accountID); got != 1 {
		t.Fatalf("accounts = %d, want 1", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM domains WHERE account_id=$1 AND name='example.com'`, accountID); got != 1 {
		t.Fatalf("main domain rows = %d, want 1", got)
	}
	// Addon + parked.
	for _, name := range []string{"blog.example.net", "parked.example.org"} {
		if got := countRows(t, db, `SELECT count(*) FROM domains WHERE account_id=$1 AND name=$2`, accountID, name); got != 1 {
			t.Fatalf("domain %s rows = %d, want 1", name, got)
		}
	}
	// Subdomain shop -> parent example.com.
	if got := countRows(t, db, `SELECT count(*) FROM subdomains WHERE account_id=$1 AND prefix='shop'`, accountID); got != 1 {
		t.Fatalf("subdomain rows = %d, want 1", got)
	}
	// Databases + users.
	if got := countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, accountID); got != 2 {
		t.Fatalf("database rows = %d, want 2", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1 AND name=username`, accountID); got != 2 {
		t.Fatalf("database owner usernames = %d, want 2 matching names", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM database_users WHERE account_id=$1`, accountID); got != 2 {
		t.Fatalf("database_user rows = %d, want 2", got)
	}
	// Mailboxes (sales, info) on example.com.
	if got := countRows(t, db, `SELECT count(*) FROM email_accounts WHERE account_id=$1`, accountID); got != 2 {
		t.Fatalf("email rows = %d, want 2", got)
	}
	// Forwarder contact@example.com.
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='contact@example.com'`, accountID); got != 1 {
		t.Fatalf("forwarder rows = %d, want 1", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='@example.com'`, accountID); got != 0 {
		t.Fatalf("unsupported catch-all rows = %d, want 0", got)
	}

	// Generated credentials surfaced once (account + 2 databases + 2 db users + 2 mailboxes).
	if len(res.Credentials) < 7 {
		t.Fatalf("credentials = %d, want >=7 (account + databases + db users + mailboxes)", len(res.Credentials))
	}
	if got := credentialCount(res, "database"); got != 2 {
		t.Fatalf("database credentials = %d, want 2", got)
	}

	// Re-importing the same username must refuse (account guard).
	if _, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true}); err == nil {
		t.Fatal("expected re-import of existing account to fail")
	}
}

func TestImporter_AppliesDatabaseUserGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	accountID := *res.AccountID

	// jdoe_wpuser was granted jdoe_wp; jdoe_shop was granted jdoe_store.
	for _, tc := range []struct{ user, database string }{
		{"jdoe_wpuser", "jdoe_wp"},
		{"jdoe_shop", "jdoe_store"},
	} {
		got := countRows(t, db, `SELECT count(*) FROM database_user_grants g
			JOIN database_users u ON u.id = g.user_id
			JOIN databases d ON d.id = g.database_id
			WHERE u.account_id=$1 AND u.username=$2 AND d.name=$3 AND 'ALL' = ANY(g.privileges)`,
			accountID, tc.user, tc.database)
		if got != 1 {
			t.Fatalf("grant rows for %s -> %s = %d, want 1", tc.user, tc.database, got)
		}
	}
}

func TestImporter_ImportsDNSRecordsSkippingPanelManaged(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	zone := "$TTL 14400\n" +
		"@\tIN SOA ns1.host.net. admin.example.com. ( 1 3600 1800 1209600 86400 )\n" +
		"@\tIN NS\tns1.host.net.\n" +
		"shop\tIN NS\tns.other.example.\n" +
		"@\tIN A\t203.0.113.5\n" +
		"www\tIN CNAME\texample.com.\n" +
		"www.example.com\t300 IN CNAME\texample.com.\n" +
		"shop\tIN A\t203.0.113.9\n" +
		"@\tIN MX\t0 mail.example.com.\n" +
		"mail\tIN A\t203.0.113.5\n" +
		"@\tIN TXT\t\"v=spf1 +mx ~all\"\n" +
		"_dmarc\tIN TXT\t\"v=DMARC1; p=none\"\n" +
		"_acme-challenge\tIN TXT\t\"token\"\n"
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":                 "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/userdata/main":           "main_domain: example.com\n",
		"cpmove-jdoe/userdata/example.com":    "documentroot: /home/jdoe/public_html\n",
		"cpmove-jdoe/dnszones/example.com.db": zone,
	})
	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	accountID := *res.AccountID

	zoneFilter := `FROM dns_records r
		JOIN dns_zones z ON z.id = r.zone_id
		JOIN domains d ON d.id = z.domain_id
		WHERE d.account_id=$1 AND d.name='example.com'`
	// Imported: custom web records.
	if got := countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='CNAME' AND r.name='www'`, accountID); got != 1 {
		t.Fatalf("www CNAME rows = %d, want 1", got)
	}
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='CNAME' AND r.name='www.example.com' AND r.ttl=300`, accountID),
		"the relative www.example.com owner must keep its own record")
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='CNAME' AND r.name='www' AND r.ttl=14400`, accountID),
		"importing a distinct owner must not update www's TTL")
	if got := countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='A' AND r.name='shop' AND r.content='203.0.113.9'`, accountID); got != 1 {
		t.Fatalf("shop A rows = %d, want 1", got)
	}
	if got := countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='A' AND r.name='@' AND r.content='203.0.113.5'`, accountID); got != 1 {
		t.Fatalf("apex A rows = %d, want 1", got)
	}
	// Skipped: panel-managed records must not be imported from cPanel.
	for _, skip := range []struct{ what, cond string }{
		{"MX", "r.type='MX'"},
		{"mail A", "r.type='A' AND r.name='mail'"},
		{"SPF", "r.type='TXT' AND r.name='@'"},
		{"DMARC", "r.type='TXT' AND r.name='_dmarc'"},
		{"cPanel apex NS", "r.type='NS' AND r.name='@' AND r.content='ns1.host.net.'"},
		{"acme", "r.name='_acme-challenge'"},
	} {
		if got := countRows(t, db, `SELECT count(*) `+zoneFilter+` AND `+skip.cond, accountID); got != 0 {
			t.Fatalf("%s rows = %d, want 0 (panel-managed, not imported)", skip.what, got)
		}
	}
	// The zone publishes the fleet nameservers, like every other zone.
	var nameservers []string
	require.NoError(t, db.QueryRow(`SELECT z.nameservers FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		WHERE d.account_id=$1 AND d.name='example.com'`, accountID).Scan(pq.Array(&nameservers)))
	require.Equal(t, []string{"ns1.fleet.test.", "ns2.fleet.test."}, nameservers)
	for _, ns := range nameservers {
		require.Equal(t, 1, countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='NS' AND r.name='@' AND r.content=$2`, accountID, ns),
			"apex NS %s", ns)
	}
	require.Equal(t, 2, countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='NS' AND r.name='@'`, accountID))
	// A subdelegation is the tenant's, not the panel's.
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) `+zoneFilter+` AND r.type='NS' AND r.name='shop' AND r.content='ns.other.example.'`, accountID))
}

func TestImporter_ImportDNSWithoutFleetNameserversCreatesNoZone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	useFleetNameservers(t)

	plan := &MigrationPlan{
		Username:   "jdoe",
		MainDomain: "example.com",
		Domains:    []DomainEntry{{Name: "example.com", Type: DomainMain}},
		Warnings:   []string{},
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	accountID := *res.AccountID
	domainIDs := map[string]uuid.UUID{}
	require.NoError(t, im.loadDomainIDs(ctx, accountID, domainIDs))

	res2 := &ImportResult{Actions: []Action{}, Warnings: []string{}, Summary: map[string]int{}}
	im.importDNS(ctx, &MigrationPlan{DNSRecords: []DNSRecordEntry{
		{Zone: "example.com", Name: "www", Type: "A", Content: "203.0.113.10", TTL: 300},
	}}, accountID, res2, domainIDs)

	require.Equal(t, []Action{{Kind: "dns_zone", Name: "example.com", Status: "error", Detail: "fleet nameservers are not configured"}}, res2.Actions)
	require.Zero(t, countRows(t, db, `SELECT count(*) FROM dns_zones WHERE domain_id=$1`, domainIDs["example.com"]))
}

func TestImporter_ImportDNSUpdatesExistingRecordTTL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	useFleetNameservers(t, "ns1.fleet.test")

	plan := &MigrationPlan{
		Username:   "jdoe",
		MainDomain: "example.com",
		Domains:    []DomainEntry{{Name: "example.com", Type: DomainMain}},
		Warnings:   []string{},
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	accountID := *res.AccountID

	domainIDs := map[string]uuid.UUID{}
	if err := im.loadDomainIDs(ctx, accountID, domainIDs); err != nil {
		t.Fatalf("load domain ids: %v", err)
	}
	domainID, ok := domainIDs["example.com"]
	if !ok {
		t.Fatalf("domain ids = %+v, want example.com", domainIDs)
	}
	zone, err := im.zoneCreator.EnsureZone(ctx, &models.Domain{ID: domainID, Name: "example.com"})
	if err != nil {
		t.Fatalf("ensure DNS zone: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO dns_records (zone_id, type, name, content, ttl, priority)
		VALUES ($1, 'A', 'www', '203.0.113.10', 3600, 0)`, zone.ID); err != nil {
		t.Fatalf("seed dns record: %v", err)
	}

	res2 := &ImportResult{Actions: []Action{}, Warnings: []string{}, Summary: map[string]int{}}
	im.importDNS(ctx, &MigrationPlan{DNSRecords: []DNSRecordEntry{{
		Zone: "example.com", Name: "www", Type: "A", Content: "203.0.113.10", TTL: 14400,
	}}}, accountID, res2, domainIDs)
	if res2.Summary["update"] != 1 || res2.Summary["create"] != 0 {
		t.Fatalf("dns import summary = %+v, want one update and no creates", res2.Summary)
	}

	var count, ttl int
	if err := db.QueryRow(`SELECT count(*), COALESCE(max(ttl), 0)
		FROM dns_records WHERE zone_id=$1 AND type='A' AND name='www' AND content='203.0.113.10'`, zone.ID).Scan(&count, &ttl); err != nil {
		t.Fatalf("query dns records: %v", err)
	}
	if count != 1 || ttl != 14400 {
		t.Fatalf("www A rows/ttl = %d/%d, want 1/14400", count, ttl)
	}
}

// A cPanel archive cannot change the address of a fleet nameserver.
func TestImporter_ImportDNSKeepsNameserverRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	useFleetNameservers(t, "ns1.example.com")

	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(t.Context(), &MigrationPlan{
		Username: "jdoe", MainDomain: "example.com",
		Domains: []DomainEntry{{Name: "example.com", Type: DomainMain}},
	}, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	domainIDs := map[string]uuid.UUID{}
	require.NoError(t, im.loadDomainIDs(t.Context(), *res.AccountID, domainIDs))
	zone, err := im.zoneCreator.EnsureZone(t.Context(), &models.Domain{ID: domainIDs["example.com"], Name: "example.com"})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO dns_records (zone_id, type, name, content, ttl) VALUES ($1, 'A', 'ns1', '203.0.113.1', 3600)`, zone.ID)
	require.NoError(t, err)

	got := &ImportResult{Summary: map[string]int{}}
	im.importDNS(t.Context(), &MigrationPlan{DNSRecords: []DNSRecordEntry{
		{Zone: "example.com", Name: "NS1", Type: "A", Content: "203.0.113.1", TTL: 60},
		{Zone: "example.com", Name: "NS1.example.com.", Type: "A", Content: "203.0.113.99", TTL: 300},
		{Zone: "example.com", Name: "blog", Type: "A", Content: "203.0.113.5", TTL: 300},
	}}, *res.AccountID, got, domainIDs)
	require.Equal(t, 2, got.Summary["skip"], "%+v", got.Actions)
	for _, action := range got.Actions {
		if action.Status == "skip" {
			require.Equal(t, "nameserver address managed by the panel", action.Detail)
		}
	}
	require.Equal(t, 1, got.Summary["create"], "%+v", got.Actions)
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM dns_records WHERE zone_id=$1 AND name='ns1'`, zone.ID))
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM dns_records WHERE zone_id=$1 AND name='ns1' AND content='203.0.113.1' AND ttl=3600`, zone.ID))
}

// A cPanel zone with its own apex CAA replaces the panel's CAA rows, and a
// CAA record the node would refuse is left out.
func TestImporter_ImportDNSTenantApexCAA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	useFleetNameservers(t, "ns1.fleet.test")

	plan := &MigrationPlan{
		Username:   "jdoe",
		MainDomain: "example.com",
		Domains:    []DomainEntry{{Name: "example.com", Type: DomainMain}},
		Warnings:   []string{},
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	accountID := *res.AccountID
	domainIDs := map[string]uuid.UUID{}
	require.NoError(t, im.loadDomainIDs(ctx, accountID, domainIDs))
	zone, err := im.zoneCreator.EnsureZone(ctx, &models.Domain{ID: domainIDs["example.com"], Name: "example.com"})
	require.NoError(t, err)
	for _, issuer := range service.DefaultCAAIssuers {
		_, err := db.Exec(`INSERT INTO dns_records (zone_id, type, name, content, ttl, priority, managed)
			VALUES ($1, 'CAA', '@', $2, 3600, 0, true)`, zone.ID, `0 issue "`+issuer+`"`)
		require.NoError(t, err)
	}

	res2 := &ImportResult{Actions: []Action{}, Warnings: []string{}, Summary: map[string]int{}}
	im.importDNS(ctx, &MigrationPlan{DNSRecords: []DNSRecordEntry{
		{Zone: "example.com", Name: "@", Type: "CAA", Content: `0 issue "digicert.com"`, TTL: 3600},
		{Zone: "example.com", Name: "blog", Type: "CAA", Content: `256 issue "digicert.com"`, TTL: 3600},
	}}, accountID, res2, domainIDs)

	count := func(cond string) int {
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_records WHERE zone_id=$1 AND type='CAA' AND `+cond, zone.ID).Scan(&n))
		return n
	}
	require.Equal(t, 1, count(`name='@' AND NOT managed AND content='0 issue "digicert.com"'`))
	require.Equal(t, 0, count(`managed`), "the tenant's apex CAA replaces the panel's rows")
	require.Equal(t, 0, count(`name='blog'`), "an invalid CAA record is not imported")
	require.Equal(t, 1, res2.Summary["skip"])
	_, err = db.Exec(`DELETE FROM dns_records WHERE zone_id=$1 AND type='CAA'`, zone.ID)
	require.NoError(t, err)
	_, _, err = im.caa.Reconcile(ctx, zone.ID)
	require.NoError(t, err)
	im.importDNS(ctx, &MigrationPlan{DNSRecords: []DNSRecordEntry{
		{Zone: "example.com", Name: "@", Type: "CAA", Content: `0 issue "letsencrypt.org"`, TTL: 3600},
	}}, accountID, res2, domainIDs)
	require.Equal(t, 1, count(`name='@' AND NOT managed AND content='0 issue "letsencrypt.org"'`))
	require.Zero(t, count("managed"))
}

func TestSkipImportedDNSRecordKeepsCustomMailAndApexTXT(t *testing.T) {
	tests := []struct {
		name string
		rec  DNSRecordEntry
		want bool
	}{
		{
			name: "panel mail host",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "mail", Type: "A", Content: "203.0.113.5"},
			want: true,
		},
		{
			name: "custom mail-prefixed host",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "mail.web", Type: "A", Content: "203.0.113.6"},
			want: false,
		},
		{
			name: "fqdn panel mail host",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "mail.example.com.", Type: "AAAA", Content: "2001:db8::5"},
			want: true,
		},
		{
			name: "apex spf",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "@", Type: "TXT", Content: `"v=spf1 +mx ~all"`},
			want: true,
		},
		{
			name: "apex split spf",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "@", Type: "TXT", Content: `"v=spf1" " include:_spf.example.net ~all"`},
			want: true,
		},
		{
			name: "apex verification mentioning spf",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "@", Type: "TXT", Content: `"google-site-verification=v=spf1-token"`},
			want: false,
		},
		{
			name: "valid caa",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "@", Type: "CAA", Content: `0 issue "letsencrypt.org"`},
			want: false,
		},
		{
			name: "caa the node cannot read",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "@", Type: "caa", Content: `0 issue (letsencrypt.org)`},
			want: true,
		},
		{
			name: "lowercase dkim type",
			rec:  DNSRecordEntry{Zone: "example.com", Name: "default._domainkey", Type: "txt", Content: `"v=DKIM1; p=abc"`},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := skipImportedDNSRecord(tt.rec)
			if got != tt.want {
				t.Fatalf("skipImportedDNSRecord(%+v) = %v, want %v", tt.rec, got, tt.want)
			}
		})
	}
}

func TestImporter_ResourceIdempotency(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, _ := Parse(bytes.NewReader(sampleArchive(t)))
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	accountID := *res.AccountID

	// Re-run just the domain importer with a pre-populated id map; every
	// domain should be skipped, none duplicated.
	domainIDs := map[string]uuid.UUID{}
	if err := im.loadDomainIDs(ctx, accountID, domainIDs); err != nil {
		t.Fatalf("load domain ids: %v", err)
	}
	res2 := &ImportResult{Summary: map[string]int{}}
	im.importDomains(ctx, plan, accountID, res2, domainIDs, "")
	if res2.Summary["create"] != 0 {
		t.Fatalf("second domain run created %d rows, want 0 (all skipped)", res2.Summary["create"])
	}
	if got := countRows(t, db, `SELECT count(*) FROM domains WHERE account_id=$1 AND name='blog.example.net'`, accountID); got != 1 {
		t.Fatalf("addon domain duplicated: %d rows", got)
	}
}

func TestValidSQLIdentifierForExistingDatabases(t *testing.T) {
	// The account API accepts up to the engine's identifier limit (64 for
	// MariaDB, 63 for PostgreSQL) so an account prefix leaves room for a
	// name; the 32-character cap it used to have no longer applies.
	tests := []struct {
		engine string
		name   string
		want   bool
	}{
		{engine: "mysql", name: "jdoe_wp", want: true},
		{engine: "mysql", name: "A1", want: true},
		{engine: "mysql", name: "a", want: false},
		{engine: "mysql", name: "_hidden", want: false},
		{engine: "mysql", name: "1db", want: false},
		{engine: "mysql", name: "db-name", want: false},
		{engine: "mysql", name: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", want: true},
		{engine: "mysql", name: strings.Repeat("a", 64), want: true},
		{engine: "mysql", name: strings.Repeat("a", 65), want: false},
		{engine: "postgresql", name: strings.Repeat("a", 63), want: true},
		{engine: "postgresql", name: strings.Repeat("a", 64), want: false},
		{engine: "mysql", name: "mysql", want: false},
		{engine: "mysql", name: "root", want: false},
		{engine: "postgresql", name: "postgres", want: false},
		{engine: "postgresql", name: "pg_monitor", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.engine+"/"+tt.name, func(t *testing.T) {
			if got := validSQLIdentifier(tt.engine, tt.name); got != tt.want {
				t.Fatalf("validSQLIdentifier(%q, %q) = %v, want %v", tt.engine, tt.name, got, tt.want)
			}
		})
	}
}

func TestImporter_RefusesForeignDomainBeforeCreatingAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	importUser := "imp" + suffix
	foreignUser := "foreign" + suffix
	mainDomain := importUser + ".example.test"
	foreignDomain := "taken-" + suffix + ".example.test"
	cleanupTestUser(t, db, importUser)
	cleanupTestUser(t, db, foreignUser)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	defer cleanupTestUser(t, db, importUser)
	defer cleanupTestUser(t, db, foreignUser)

	seedImportAccount(t, ctx, db, ownerID, nodeID, foreignUser, foreignDomain)

	plan := &MigrationPlan{
		Username:   importUser,
		MainDomain: mainDomain,
		Domains: []DomainEntry{
			{Name: mainDomain, Type: DomainMain},
			{Name: foreignDomain, Type: DomainAddon},
		},
		Warnings: []string{},
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err == nil {
		t.Fatal("expected foreign domain conflict")
	}
	if res == nil || res.AccountID != nil {
		t.Fatalf("foreign domain conflict must happen before account create, result=%+v", res)
	}
	if got := countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, importUser); got != 0 {
		t.Fatalf("import user rows = %d, want 0", got)
	}
}

func TestImporter_RefusesForeignSubdomainDomainBeforeCreatingAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	importUser := "imp" + suffix
	foreignUser := "foreign" + suffix
	mainDomain := importUser + ".example.test"
	foreignDomain := "blog-" + suffix + ".example.test"
	cleanupTestUser(t, db, importUser)
	cleanupTestUser(t, db, foreignUser)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	defer cleanupTestUser(t, db, importUser)
	defer cleanupTestUser(t, db, foreignUser)

	seedImportAccount(t, ctx, db, ownerID, nodeID, foreignUser, foreignDomain)

	plan := &MigrationPlan{
		Username:   importUser,
		MainDomain: mainDomain,
		Domains: []DomainEntry{
			{Name: mainDomain, Type: DomainMain},
			{Name: foreignDomain, Type: DomainSubdomain},
		},
		Warnings: []string{},
	}
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err == nil {
		t.Fatal("expected foreign subdomain domain conflict")
	}
	if res == nil || res.AccountID != nil {
		t.Fatalf("foreign domain conflict must happen before account create, result=%+v", res)
	}
	if got := countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, importUser); got != 0 {
		t.Fatalf("import user rows = %d, want 0", got)
	}
}

func TestImporter_ImportForwardersSupportsCatchAllAndSkipsSpecialTargets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	plan.Forwarders = append(plan.Forwarders,
		ForwarderEntry{Source: "contact@example.com", Destination: "ops@example.net"},
		ForwarderEntry{Source: "@example.com", Destination: "CatchAll@Example.NET"},
	)

	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	accountID := *res.AccountID
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='@example.com' AND destination='CatchAll@example.net'`, accountID); got != 1 {
		t.Fatalf("catch-all forwarder rows = %d, want 1", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='contact@example.com'`, accountID); got != 2 {
		t.Fatalf("multi-destination forwarder rows = %d, want 2", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND destination=':blackhole:'`, accountID); got != 0 {
		t.Fatalf("blackhole forwarder rows = %d, want 0", got)
	}
	if res.Summary["skip"] == 0 {
		t.Fatal("expected unsupported blackhole target to be recorded as skipped")
	}
}

func TestImporter_DryRunWritesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, _ := Parse(bytes.NewReader(sampleArchive(t)))
	im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
	res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: false})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if res.AccountID != nil {
		t.Fatal("dry-run must not create an account")
	}
	if len(res.Actions) == 0 {
		t.Fatal("dry-run should still list planned actions")
	}
	if got := countRows(t, db, `SELECT count(*) FROM users WHERE username='jdoe'`); got != 0 {
		t.Fatalf("dry-run created %d users, want 0", got)
	}
}

func TestImporter_PlanResourcesSkipsMissingDatabaseGrants(t *testing.T) {
	plan := &MigrationPlan{
		Databases: []DatabaseEntry{{Name: "jdoe_wp", Engine: "mysql"}},
		DatabaseUsers: []DatabaseUserEntry{{
			Username:  "jdoe_wpuser",
			Databases: []string{"jdoe_missing", "jdoe_wp"},
		}},
	}
	res := &ImportResult{Summary: map[string]int{}}

	(&Importer{}).planResources(plan, res)

	var grantActions []Action
	for _, action := range res.Actions {
		if action.Kind == "grant" {
			grantActions = append(grantActions, action)
		}
	}
	if len(grantActions) != 1 {
		t.Fatalf("grant actions = %+v, want one action", grantActions)
	}
	if grantActions[0].Name != "jdoe_wpuser" || grantActions[0].Detail != "jdoe_wp" {
		t.Fatalf("grant action = %+v, want jdoe_wp only", grantActions[0])
	}
	if !warningsContain(res.Warnings, "jdoe_wpuser", "jdoe_missing", "database not imported") {
		t.Fatalf("warnings = %+v, want missing database warning", res.Warnings)
	}
}

func TestImporter_RequiresReseller(t *testing.T) {
	im := &Importer{}
	_, err := im.Import(context.Background(), &MigrationPlan{Username: "x", MainDomain: "x.com"}, ImportOptions{})
	if err == nil {
		t.Fatal("expected error when reseller id is missing")
	}
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func seedImportAccount(t *testing.T, ctx context.Context, db *sql.DB, ownerID, nodeID uuid.UUID, username, mainDomain string) {
	t.Helper()
	accountSvc := service.NewAccountService(db, service.NewNodeProvisionService(db), service.NewEventDispatcher())
	if _, _, err := accountSvc.CreateAccount(ctx, service.CreateAccountInput{
		Username:    username,
		Email:       username + "@example.test",
		Password:    "password",
		DisplayName: username,
		ResellerID:  ownerID,
		NodeID:      &nodeID,
		MainDomain:  mainDomain,
	}); err != nil {
		t.Fatalf("seed account %q: %v", username, err)
	}
}

func credentialCount(res *ImportResult, kind string) int {
	var count int
	for _, c := range res.Credentials {
		if c.Kind == kind {
			count++
		}
	}
	return count
}
