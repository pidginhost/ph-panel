package service

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/crypto"
	coredb "github.com/pidginhost/phpanel/core/internal/db"
	"github.com/pidginhost/phpanel/core/internal/domainname"
	"github.com/pidginhost/phpanel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

var (
	clusterMigrateOnce sync.Once
	clusterMigrateErr  error
)

func clusterTestDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	clusterMigrateOnce.Do(func() {
		clusterMigrateErr = coredb.RunMigrations(dsn, os.DirFS(filepath.Join("..", "..", "migrations")))
	})
	require.NoError(t, clusterMigrateErr)
	return db
}

func clusterTestKeyring(t *testing.T) *crypto.Keyring {
	t.Helper()
	kr, err := crypto.NewKeyring(hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef")), "")
	require.NoError(t, err)
	return kr
}

type clusterNodeSeed struct {
	ipv4, ipv6 string
	pin        []byte
	enrolled   int64 // agent-reported desired generation
	dnsOff     bool
}

func seedClusterNode(t *testing.T, db *sql.DB, s clusterNodeSeed) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, ipv6_address, dns_enabled, status)
		VALUES ($1, $2, $2, $3, $4, $5, 'active')`, id, "dnsc-"+id.String(), s.ipv4, s.ipv6, !s.dnsOff)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`, id)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, id)
	})
	if s.pin != nil || s.enrolled > 0 {
		_, err = db.Exec(`INSERT INTO node_dns_identity (node_id, reported_pin, approved_pin, desired_generation)
			VALUES ($1, $2, $2, $3)`, id, s.pin, s.enrolled)
		require.NoError(t, err)
	}
	return id
}

// seedClusterDomain adds an account on nodeID with one domain and returns
// the domain; no zone yet.
func seedClusterDomain(t *testing.T, db *sql.DB, nodeID uuid.UUID, name, accountStatus string) *models.Domain {
	t.Helper()
	user, account, domain := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $2, $3, $4, '/home/test', $5)`, account, user, nodeID, name, accountStatus)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/test/public_html')`, domain, account, name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, domain)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, account)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, user)
	})
	return &models.Domain{ID: domain, AccountID: account, Name: name}
}

func seedClusterZone(t *testing.T, db *sql.DB, nodeID uuid.UUID, name, accountStatus string) uuid.UUID {
	t.Helper()
	d := seedClusterDomain(t, db, nodeID, name, accountStatus)
	var zone uuid.UUID
	require.NoError(t, db.QueryRow(`INSERT INTO dns_zones (domain_id) VALUES ($1) RETURNING id`, d.ID).Scan(&zone))
	return zone
}

func confirmClusterZone(t *testing.T, db *sql.DB, zoneID uuid.UUID, revision int64, nodeID uuid.UUID) {
	t.Helper()
	_, err := db.Exec(`UPDATE dns_zones SET primary_confirmed_at = NOW(), primary_confirmed_revision = $2,
		primary_confirmed_node_id = $3 WHERE id = $1`, zoneID, revision, nodeID)
	require.NoError(t, err)
}

func uniqueZoneName(prefix string) string {
	return prefix + "-" + uuid.NewString()[:8] + ".example.com"
}

func readView(t *testing.T, db *sql.DB, b *ClusterSnapshotBuilder, m ClusterMembership) *ClusterView {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	v, err := b.LoadView(t.Context(), tx, m)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return v
}

func viewZone(v *ClusterView, name string) (ClusterZone, bool) {
	for _, z := range v.Zones {
		if z.Name == name {
			return z, true
		}
	}
	return ClusterZone{}, false
}

func secondaryZones(t *testing.T, v *ClusterView, id uuid.UUID) []string {
	t.Helper()
	var out []string
	for _, s := range buildValid(t, v, id).GetSecondaries() {
		out = append(out, s.GetZone())
	}
	return out
}

func TestClusterSnapshotLoadViewFromDB(t *testing.T) {
	db := clusterTestDB(t)
	ctx := t.Context()
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))

	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1", ipv6: "2001:db8::1", pin: seqBytes(0x10)})
	d := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.2", pin: seqBytes(0x20)})
	x := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.3", pin: seqBytes(0x30)})
	// A former participant whose address is a legacy hostname.
	w := seedClusterNode(t, db, clusterNodeSeed{ipv4: "legacy.example.test", enrolled: 3})
	off := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.9", dnsOff: true})

	hOK, hRetry := uniqueZoneName("h-ok"), uniqueZoneName("h-retry")
	xSuspended, xPending, offZone := uniqueZoneName("x-susp"), uniqueZoneName("x-pend"), uniqueZoneName("off")
	confirmClusterZone(t, db, seedClusterZone(t, db, h, hOK, "active"), 1, h)
	retry := seedClusterZone(t, db, h, hRetry, "active")
	confirmClusterZone(t, db, retry, 1, h)
	_, err := db.Exec(`UPDATE dns_zones SET serial = 2 WHERE id = $1`, retry) // a later push not yet verified
	require.NoError(t, err)
	confirmClusterZone(t, db, seedClusterZone(t, db, x, xSuspended, "suspended"), 1, x)
	seedClusterZone(t, db, x, xPending, "active")
	seedClusterZone(t, db, off, offZone, "active")

	m := ClusterMembership{Revision: 7, Active: []uuid.UUID{h, d}}
	v := readView(t, db, b, m)
	assert.Equal(t, m, v.Membership)
	assert.Subset(t, v.MissingKeys(), []uuid.UUID{h, x})

	// Keys are created in a separate write transaction, then the view is read again.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, b.ProvisionKeys(ctx, tx, []uuid.UUID{h, x}))
	require.NoError(t, tx.Commit())
	v = readView(t, db, b, m)
	assert.NotContains(t, v.MissingKeys(), h)
	assert.NotContains(t, v.MissingKeys(), x)
	assert.Len(t, v.Keys[h].Secret, 32)

	z, ok := viewZone(v, hOK)
	require.True(t, ok)
	assert.Equal(t, ClusterZone{Name: hOK, PrimaryNodeID: h, Confirmed: true, Verified: true, Revision: 1}, z)
	z, ok = viewZone(v, hRetry)
	require.True(t, ok)
	assert.Equal(t, ClusterZone{Name: hRetry, PrimaryNodeID: h, Confirmed: true, Verified: false, Revision: 2}, z, "convergence pending")
	z, ok = viewZone(v, xSuspended)
	require.True(t, ok, "a suspended account keeps its zones")
	assert.True(t, z.Confirmed)
	z, ok = viewZone(v, xPending)
	require.True(t, ok)
	assert.False(t, z.Confirmed)
	_, ok = viewZone(v, offZone)
	assert.False(t, ok, "a node without DNS is not a primary")
	assert.NotEmpty(t, v.Nodes[w].Problem)
	assert.True(t, v.Nodes[w].Enrolled)

	assert.Equal(t, "[192.0.2.1 2001:db8::1]", fmt.Sprint(v.Nodes[h].Addrs))
	got := secondaryZones(t, v, d)
	assert.Contains(t, got, hOK)
	assert.Contains(t, got, hRetry, "a failed update keeps the zone published")
	assert.Contains(t, got, xSuspended)
	assert.NotContains(t, got, xPending)
	assert.Contains(t, secondaryZones(t, v, h), xSuspended)
	xs := buildValid(t, v, x)
	assert.ElementsMatch(t, []string{h.String(), d.String()}, xs.GetPrimary().GetPublisherNodeIds())

	// The withdrawn hostname node is ignored by everyone else and gets an empty cleanup.
	req, participates, err := BuildNodeSnapshot(v, w)
	require.NoError(t, err)
	assert.True(t, participates)
	assert.Empty(t, req.GetPeers())
	assert.Contains(t, v.Targets(), w)

	// The same hostname on a publisher blocks with the node named.
	_, err = db.Exec(`UPDATE nodes SET ip_address = 'legacy.example.test' WHERE id = $1`, d)
	require.NoError(t, err)
	v = readView(t, db, b, m)
	_, _, err = BuildNodeSnapshot(v, h)
	require.ErrorContains(t, err, d.String())
}

// A domain stored before names were normalised keeps its case in the
// database. The cluster carries it in lowercase, as the nameservers and
// the zone health samples name it, instead of refusing every snapshot.
func TestClusterSnapshotLowercasesLegacyNames(t *testing.T) {
	db := clusterTestDB(t)
	ctx := t.Context()
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))
	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.21", pin: seqBytes(0x40)})
	d := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.22", pin: seqBytes(0x50)})
	name := uniqueZoneName("legacy")
	stored := "Legacy" + strings.TrimPrefix(name, "legacy")
	confirmClusterZone(t, db, seedClusterZone(t, db, h, stored, "active"), 1, h)

	m := ClusterMembership{Revision: 3, Active: []uuid.UUID{h, d}}
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, b.ProvisionKeys(ctx, tx, []uuid.UUID{h, d}))
	require.NoError(t, tx.Commit())
	v := readView(t, db, b, m)
	_, ok := viewZone(v, name)
	require.True(t, ok, "the view names the zone in lowercase")
	_, ok = viewZone(v, stored)
	assert.False(t, ok)
	assert.Contains(t, secondaryZones(t, v, d), name)
}

func TestClusterSnapshotActiveMembership(t *testing.T) {
	db := clusterTestDB(t)
	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1", pin: seqBytes(0x10)})
	d := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.2", pin: seqBytes(0x20)})
	useClusterFleet(t, db, 5, h, d)

	read := func() ClusterMembership {
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		require.NoError(t, err)
		defer tx.Rollback() //nolint:errcheck
		m, err := LoadActiveMembership(t.Context(), tx)
		require.NoError(t, err)
		return m
	}
	assert.Equal(t, ClusterMembership{Revision: 5, Active: []uuid.UUID{h, d}}, read())
	_, err := db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
	require.NoError(t, err)
	assert.Equal(t, ClusterMembership{}, read())
}

// useClusterFleet stores the fleet nameserver setting with nodes bound to
// ns<i>.example.com and restores the previous value after the test.
func useClusterFleet(t *testing.T, db *sql.DB, revision int64, nodes ...uuid.UUID) {
	t.Helper()
	var prev sql.NullString
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, FleetNameserversKey).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
		if prev.Valid {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, FleetNameserversKey, prev.String)
		}
	})
	entries := make([]FleetNameserver, len(nodes))
	for i, n := range nodes {
		entries[i] = FleetNameserver{Name: "ns" + string(rune('1'+i)) + ".example.com", NodeID: n}
	}
	raw, err := json.Marshal(fleetNameserversDoc{Version: fleetNameserversVersion, Revision: revision, Entries: entries})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, FleetNameserversKey, string(raw))
	require.NoError(t, err)
}

// failingQuerier passes queries through to q but makes call number fail
// (0-based) in the given way.
func failingQuerier(q viewQuerier, call int, mode string, calls *int) viewQuerier {
	return func(ctx context.Context, query string, args ...any) (viewRows, error) {
		n := *calls
		*calls++
		if n == call && mode == "query" {
			return nil, errors.New("injected query failure")
		}
		rows, err := q(ctx, query, args...)
		if err != nil || n != call {
			return rows, err
		}
		return &failingRows{viewRows: rows, mode: mode}, nil
	}
}

type failingRows struct {
	viewRows
	mode string
}

func (r *failingRows) Scan(dest ...any) error {
	if r.mode == "scan" {
		return errors.New("injected scan failure")
	}
	return r.viewRows.Scan(dest...)
}

func (r *failingRows) Next() bool {
	if r.mode == "rows" {
		return false
	}
	return r.viewRows.Next()
}

func (r *failingRows) Err() error {
	if r.mode == "rows" {
		return errors.New("injected rows failure")
	}
	return r.viewRows.Err()
}

func TestBuildSnapshotInventoryErrorSendsNothing(t *testing.T) {
	db := clusterTestDB(t)
	ctx := t.Context()
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))
	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1", pin: seqBytes(0x10)})
	d := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.2", pin: seqBytes(0x20)})
	confirmClusterZone(t, db, seedClusterZone(t, db, h, uniqueZoneName("inv"), "active"), 1, h)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, b.ProvisionKeys(ctx, tx, []uuid.UUID{h}))
	require.NoError(t, tx.Commit())
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}

	calls := 0
	v, err := b.loadView(ctx, failingQuerier(dbQuerier(db), -1, "", &calls), m, nil, true)
	require.NoError(t, err)
	require.NotNil(t, v)
	queries := calls
	require.Equal(t, 3, queries, "zones, nodes and keys")

	for call := range queries {
		for _, mode := range []string{"query", "scan", "rows"} {
			calls = 0
			v, err := b.loadView(ctx, failingQuerier(dbQuerier(db), call, mode, &calls), m, nil, true)
			require.Error(t, err, "query %d %s", call, mode)
			assert.Nil(t, v, "query %d %s must discard the whole view", call, mode)
		}
	}

	// A key that does not decrypt also discards the view.
	other, err := crypto.NewKeyring(hex.EncodeToString([]byte("fedcba9876543210fedcba9876543210")), "")
	require.NoError(t, err)
	v, err = NewClusterSnapshotBuilder(other).loadView(ctx, dbQuerier(db), m, nil, true)
	require.Error(t, err)
	assert.Nil(t, v)

	// Missing encryption configuration is an error, not a worker panic.
	require.NotPanics(t, func() {
		v, err = NewClusterSnapshotBuilder(nil).loadView(ctx, dbQuerier(db), m, nil, true)
	})
	require.ErrorIs(t, err, repo.ErrTSIGEncryptionNotConfigured)
	assert.Nil(t, v)
}

func TestClusterSnapshotRejectsChangedConfirmedPrimary(t *testing.T) {
	db := clusterTestDB(t)
	h, d, other := capacityNodes(t, db)
	domain := seedClusterDomain(t, db, h, uniqueZoneName("owner"), "active")
	var zone uuid.UUID
	require.NoError(t, db.QueryRow(`INSERT INTO dns_zones (domain_id) VALUES ($1) RETURNING id`, domain.ID).Scan(&zone))
	confirmClusterZone(t, db, zone, 1, h)
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))
	m := ClusterMembership{Active: []uuid.UUID{h, d}}
	for _, target := range []any{other, nil} {
		_, err := db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, target, domain.AccountID)
		require.NoError(t, err)
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		require.NoError(t, err)
		v, err := b.LoadView(t.Context(), tx, m)
		require.NoError(t, tx.Rollback())
		require.ErrorContains(t, err, domain.Name, "never drop or redirect a published zone after losing its confirmed primary")
		assert.Nil(t, v)
	}
}

func TestPrimaryConfirmedMigrationNoBackfill(t *testing.T) {
	db := clusterTestDB(t)
	ctx := t.Context()
	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1"})
	zone := seedClusterZone(t, db, h, uniqueZoneName("mig"), "active")
	confirmClusterZone(t, db, zone, 1, h)
	// Later migrations depend on these columns: roll back to before 000187
	// in reverse order and forward again.
	ups, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	require.NoError(t, err)
	var from []string
	for _, f := range ups {
		if filepath.Base(f) >= "000187_" {
			from = append(from, strings.TrimSuffix(f, ".up.sql"))
		}
	}
	slices.Sort(from)
	require.NotEmpty(t, from)
	require.Equal(t, "000187_dns_zone_primary_confirmed", filepath.Base(from[0]))

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	run := func(file string) {
		t.Helper()
		body, err := os.ReadFile(file)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(body))
		require.NoError(t, err, file)
	}
	for i := len(from) - 1; i >= 0; i-- {
		run(from[i] + ".down.sql")
	}
	for _, m := range from {
		run(m + ".up.sql")
	}

	var confirmedAt sql.NullTime
	var revision sql.NullInt64
	var node uuid.NullUUID
	var attempts int
	var due bool
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT primary_confirmed_at, primary_confirmed_revision,
		primary_confirmed_node_id, publication_attempts, publication_next_attempt_at <= NOW()
		FROM dns_zones WHERE id = $1`, zone).Scan(&confirmedAt, &revision, &node, &attempts, &due))
	assert.False(t, confirmedAt.Valid, "existing zones start unconfirmed")
	assert.False(t, revision.Valid)
	assert.False(t, node.Valid)
	assert.Zero(t, attempts)
	assert.True(t, due, "existing zones are due for publication")

	_, err = tx.ExecContext(ctx, `SAVEPOINT partial`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE dns_zones SET primary_confirmed_at = NOW() WHERE id = $1`, zone)
	assert.Error(t, err, "confirmation needs its revision and node")
}

// ---------------------------------------------------------------------------
// Capacity
// ---------------------------------------------------------------------------

func TestClusterCapacityExactSnapshotBytes(t *testing.T) {
	b := NewClusterSnapshotBuilder(nil)
	primary := snapH.String()
	req := &agentv1.ApplyDNSClusterRequest{
		NodeId:         snapD.String(),
		LocalAddresses: []string{"198.51.100.2"},
	}
	entrySize := func(zone string) int {
		return proto.Size(&agentv1.ApplyDNSClusterRequest{Secondaries: []*agentv1.DNSClusterSecondaryZone{{Zone: zone, PrimaryNodeId: primary}}})
	}
	zone := func(i, length int) string {
		p := "z" + strconv.Itoa(i) + "-"
		return p + strings.Repeat("a", length-len(p))
	}
	base, err := reservedSnapshotSize(proto.CloneOf(req))
	require.NoError(t, err)
	remaining := b.limit() - base
	i := 0
	for remaining-entrySize(zone(i, 127)) >= 1000 {
		req.Secondaries = append(req.Secondaries, &agentv1.DNSClusterSecondaryZone{Zone: zone(i, 127), PrimaryNodeId: primary})
		remaining -= entrySize(zone(i, 127))
		i++
	}
	// Fill the rest exactly with seven entries of 88 to 127 bytes.
	for k := 7; k > 0; k-- {
		want := remaining / k
		length := 0
		for l := 88; l <= 127; l++ {
			if entrySize(zone(i, l)) == want {
				length = l
			}
		}
		require.NotZero(t, length, "no zone length gives a %d byte entry", want)
		req.Secondaries = append(req.Secondaries, &agentv1.DNSClusterSecondaryZone{Zone: zone(i, length), PrimaryNodeId: primary})
		remaining -= want
		i++
	}
	require.Zero(t, remaining)

	size, err := reservedSnapshotSize(proto.CloneOf(req))
	require.NoError(t, err)
	require.Equal(t, MaxClusterSnapshotBytes, size)
	require.Equal(t, 3145728, size)
	require.NoError(t, b.checkReserved(proto.CloneOf(req)))

	// The reservation assumes the largest generation: ten varint bytes.
	actual := proto.CloneOf(req)
	actual.Generation = 1
	actual.Digest = make([]byte, 32)
	assert.Equal(t, size-9, proto.Size(actual))
	require.NoError(t, CheckClusterSnapshotSize(actual))

	last := req.Secondaries[len(req.Secondaries)-1]
	last.Zone += "a"
	size, err = reservedSnapshotSize(proto.CloneOf(req))
	require.NoError(t, err)
	require.Equal(t, 3145729, size)
	require.ErrorIs(t, b.checkReserved(proto.CloneOf(req)), ErrDNSClusterCapacity)
	assert.EqualError(t, ErrDNSClusterCapacity, "DNS cluster snapshot capacity exceeded; reduce the proposed change")
}

func capacityNodes(t *testing.T, db *sql.DB) (h, d, p uuid.UUID) {
	t.Helper()
	h = seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1", ipv6: "2001:db8::1", pin: seqBytes(0x10)})
	d = seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.2", pin: seqBytes(0x20)})
	p = seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.3", ipv6: "2001:db8::3", pin: seqBytes(0x30)})
	return h, d, p
}

func largestWith(t *testing.T, db *sql.DB, b *ClusterSnapshotBuilder, m ClusterMembership, extra *ClusterZone) int {
	t.Helper()
	size, err := b.largestSnapshot(t.Context(), dbQuerier(db), m, extra)
	require.NoError(t, err)
	return size
}

func zoneCount(t *testing.T, db *sql.DB, domainID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_zones WHERE domain_id = $1`, domainID).Scan(&n))
	return n
}

func TestClusterCapacityConcurrentZoneReservations(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	a := seedClusterDomain(t, db, h, uniqueZoneName("cap-a"), "active")
	bDom := seedClusterDomain(t, db, h, uniqueZoneName("cap-b"), "active")

	creator := NewZoneCreator(db)
	// Either zone fits on its own; both together do not.
	creator.snapshots.maxBytes = largestWith(t, db, creator.snapshots, m, &ClusterZone{Name: a.Name, PrimaryNodeID: h, Confirmed: true})

	var wg sync.WaitGroup
	errs := make([]error, 2)
	start := make(chan struct{})
	for i, dom := range []*models.Domain{a, bDom} {
		wg.Go(func() {
			<-start
			_, errs[i] = creator.EnsureZone(context.Background(), dom)
		})
	}
	close(start)
	wg.Wait()

	failed := 0
	for i, err := range errs {
		dom := []*models.Domain{a, bDom}[i]
		if err != nil {
			require.ErrorIs(t, err, ErrDNSClusterCapacity)
			assert.Zero(t, zoneCount(t, db, dom.ID), "a refused zone writes nothing")
			failed++
			continue
		}
		assert.Equal(t, 1, zoneCount(t, db, dom.ID))
	}
	require.Equal(t, 1, failed, "exactly one reservation must fail")

	// Reading an existing zone never needs capacity.
	creator.snapshots.maxBytes = 1
	for i, dom := range []*models.Domain{a, bDom} {
		if errs[i] == nil {
			zone, err := creator.EnsureZone(t.Context(), dom)
			require.NoError(t, err)
			require.NotNil(t, zone)
		}
	}
}

func TestClusterCapacityZoneAndSettingsReservations(t *testing.T) {
	db := clusterTestDB(t)
	h, d, p := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	two := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	three := ClusterMembership{Revision: 2, Active: []uuid.UUID{h, d, p}}
	dom := seedClusterDomain(t, db, h, uniqueZoneName("cap-s"), "active")
	extra := &ClusterZone{Name: dom.Name, PrimaryNodeID: h, Confirmed: true}

	creator := NewZoneCreator(db)
	limit := max(largestWith(t, db, creator.snapshots, two, extra), largestWith(t, db, creator.snapshots, three, nil))
	require.Greater(t, largestWith(t, db, creator.snapshots, three, extra), limit, "fixture: the two changes must not fit together")
	creator.snapshots.maxBytes = limit
	fleet := NewFleetNameserverService(repo.NewSystemSettingsRepo(db), repo.NewNodeRepo(db), nil).WithCapacityCheck(db)
	fleet.capacity.maxBytes = limit
	entries := []FleetNameserver{
		{Name: "ns1.example.com", NodeID: h}, {Name: "ns2.example.com", NodeID: d}, {Name: "ns3.example.com", NodeID: p},
	}

	var wg sync.WaitGroup
	var zoneErr, saveErr error
	start := make(chan struct{})
	wg.Go(func() {
		<-start
		_, zoneErr = creator.EnsureZone(context.Background(), dom)
	})
	wg.Go(func() {
		<-start
		_, _, saveErr = fleet.SaveAtRevision(context.Background(), 1, entries)
	})
	close(start)
	wg.Wait()

	require.True(t, (zoneErr == nil) != (saveErr == nil), "exactly one change must fit: zone %v, settings %v", zoneErr, saveErr)
	stored, err := fleet.Load(t.Context())
	require.NoError(t, err)
	if zoneErr != nil {
		require.ErrorIs(t, zoneErr, ErrDNSClusterCapacity)
		assert.Zero(t, zoneCount(t, db, dom.ID))
		assert.Equal(t, int64(2), stored.Revision)
	} else {
		require.ErrorIs(t, saveErr, ErrDNSClusterCapacity)
		assert.Equal(t, 1, zoneCount(t, db, dom.ID))
		assert.Equal(t, int64(1), stored.Revision, "a refused settings edit writes nothing")
	}
}

func TestClusterCapacityLongZoneName(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	long := domainnametest.OfLength("capacity"+uuid.NewString()[:8], domainname.MaxZoneNameLength)
	require.Len(t, long, domainname.MaxZoneNameLength)
	short := seedClusterDomain(t, db, h, uniqueZoneName("s"), "active")
	longDom := seedClusterDomain(t, db, h, long, "active")

	creator := NewZoneCreator(db)
	creator.snapshots.maxBytes = largestWith(t, db, creator.snapshots, m, &ClusterZone{Name: short.Name, PrimaryNodeID: h, Confirmed: true})
	_, err := creator.EnsureZone(t.Context(), longDom)
	require.ErrorIs(t, err, ErrDNSClusterCapacity)
	assert.Zero(t, zoneCount(t, db, longDom.ID))
	_, err = creator.EnsureZone(t.Context(), short)
	require.NoError(t, err)
}

func TestClusterCapacityStandaloneSkipsCheck(t *testing.T) {
	db := clusterTestDB(t)
	h, _, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h)
	dom := seedClusterDomain(t, db, h, uniqueZoneName("solo"), "active")
	creator := NewZoneCreator(db)
	creator.snapshots.maxBytes = 1
	zone, err := creator.EnsureZone(t.Context(), dom)
	require.NoError(t, err)
	assert.Equal(t, []string{"ns1.example.com."}, []string(zone.Nameservers))
}

// enableNodeDNS turns DNS on for nodeID the way the admin node update
// does: write the locked row, then check capacity in the same transaction.
func enableNodeDNS(ctx context.Context, db *sql.DB, b *ClusterSnapshotBuilder, nodeID uuid.UUID) error {
	return updateClusterNode(ctx, db, b, nodeID, func(n *models.Node) { n.DNSEnabled = true })
}

func updateClusterNode(ctx context.Context, db *sql.DB, b *ClusterSnapshotBuilder, nodeID uuid.UUID, change func(*models.Node)) error {
	return repo.NewNodeRepo(db).WithLocked(ctx, nodeID, func(q repo.DBTX, n *models.Node) error {
		before := *n
		change(n)
		if err := repo.NewNodeRepo(q).Update(ctx, n); err != nil {
			return err
		}
		return b.CheckNodeDNSUpdate(ctx, q.(*sql.Tx), &before, n)
	})
}

func TestClusterCapacityNodeAddressUpdate(t *testing.T) {
	for name, change := range map[string]func(*models.Node){
		"longer IPv4": func(n *models.Node) { n.IPAddress = "198.51.100.222" },
		"add IPv6":    func(n *models.Node) { n.IPv6Address = "2001:db8::2" },
	} {
		t.Run(name, func(t *testing.T) {
			db := clusterTestDB(t)
			h, d, _ := capacityNodes(t, db)
			useClusterFleet(t, db, 1, h, d)
			seedClusterZone(t, db, h, uniqueZoneName("address"), "active")
			m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
			b := NewClusterSnapshotBuilder(nil)
			b.maxBytes = largestWith(t, db, b, m, nil)
			before, err := repo.NewNodeRepo(db).FindByID(t.Context(), d)
			require.NoError(t, err)

			err = updateClusterNode(t.Context(), db, b, d, change)
			require.ErrorIs(t, err, ErrDNSClusterCapacity)
			node, err := repo.NewNodeRepo(db).FindByID(t.Context(), d)
			require.NoError(t, err)
			assert.Equal(t, before.IPAddress, node.IPAddress, "an oversized edit must roll back")
			assert.Equal(t, before.IPv6Address, node.IPv6Address)

			b.maxBytes = 0
			require.NoError(t, updateClusterNode(t.Context(), db, b, d, change))
			node, err = repo.NewNodeRepo(db).FindByID(t.Context(), d)
			require.NoError(t, err)
			change(before)
			assert.Equal(t, before.IPAddress, node.IPAddress)
			assert.Equal(t, before.IPv6Address, node.IPv6Address)
		})
	}
}

func nodeDNSEnabled(t *testing.T, db *sql.DB, id uuid.UUID) bool {
	t.Helper()
	var on bool
	require.NoError(t, db.QueryRow(`SELECT dns_enabled FROM nodes WHERE id = $1`, id).Scan(&on))
	return on
}

func TestClusterCapacityDNSEnable(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	k := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.20", pin: seqBytes(0x50), dnsOff: true})
	kZone := uniqueZoneName("k")
	seedClusterZone(t, db, k, kZone, "active") // created while DNS was off, never sized
	b := NewClusterSnapshotBuilder(nil)
	withK := largestWith(t, db, b, m, &ClusterZone{Name: kZone, PrimaryNodeID: k, Confirmed: true})

	b.maxBytes = withK - 1
	require.ErrorIs(t, enableNodeDNS(t.Context(), db, b, k), ErrDNSClusterCapacity)
	assert.False(t, nodeDNSEnabled(t, db, k), "a refused enable leaves DNS off")

	b.maxBytes = withK
	require.NoError(t, enableNodeDNS(t.Context(), db, b, k))
	assert.True(t, nodeDNSEnabled(t, db, k))

	// Already on: other edits need no capacity.
	b.maxBytes = 1
	require.NoError(t, enableNodeDNS(t.Context(), db, b, k))
}

func TestClusterCapacityZoneAndDNSEnableReservations(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	k := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.21", pin: seqBytes(0x51), dnsOff: true})
	kZone := uniqueZoneName("k")
	seedClusterZone(t, db, k, kZone, "active")
	dom := seedClusterDomain(t, db, h, uniqueZoneName("cap-k"), "active")
	newZone := &ClusterZone{Name: dom.Name, PrimaryNodeID: h, Confirmed: true}

	creator := NewZoneCreator(db)
	limit := max(largestWith(t, db, creator.snapshots, m, newZone),
		largestWith(t, db, creator.snapshots, m, &ClusterZone{Name: kZone, PrimaryNodeID: k, Confirmed: true}))
	_, err := db.Exec(`UPDATE nodes SET dns_enabled = true WHERE id = $1`, k)
	require.NoError(t, err)
	both := largestWith(t, db, creator.snapshots, m, newZone)
	_, err = db.Exec(`UPDATE nodes SET dns_enabled = false WHERE id = $1`, k)
	require.NoError(t, err)
	require.Greater(t, both, limit, "fixture: the two changes must not fit together")
	creator.snapshots.maxBytes = limit
	b := NewClusterSnapshotBuilder(nil)
	b.maxBytes = limit

	// Hold the fleet lock so both changes queue on it: the enable must wait
	// there after its write, before sizing.
	holder, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer holder.Rollback() //nolint:errcheck
	require.NoError(t, repo.LockDNSFleetActivation(t.Context(), holder))

	var wg sync.WaitGroup
	var zoneErr, enableErr error
	wg.Go(func() { enableErr = enableNodeDNS(context.Background(), db, b, k) })
	require.Eventually(t, func() bool {
		var waiting int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting))
		return waiting == 1
	}, 5*time.Second, 10*time.Millisecond, "enabling DNS must wait for the fleet lock")
	wg.Go(func() { _, zoneErr = creator.EnsureZone(context.Background(), dom) })
	require.NoError(t, holder.Rollback())
	wg.Wait()

	require.True(t, (zoneErr == nil) != (enableErr == nil), "exactly one change must fit: zone %v, enable %v", zoneErr, enableErr)
	if zoneErr != nil {
		require.ErrorIs(t, zoneErr, ErrDNSClusterCapacity)
		assert.Zero(t, zoneCount(t, db, dom.ID))
		assert.True(t, nodeDNSEnabled(t, db, k))
	} else {
		require.ErrorIs(t, enableErr, ErrDNSClusterCapacity)
		assert.Equal(t, 1, zoneCount(t, db, dom.ID))
		assert.False(t, nodeDNSEnabled(t, db, k))
	}
}

// A confirmed zone stays published when its primary later has DNS turned
// off: losing eligibility never removes inventory.
func TestClusterSnapshotConfirmedZoneSurvivesDNSOff(t *testing.T) {
	db := clusterTestDB(t)
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))
	h := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.1", pin: seqBytes(0x10)})
	d := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.2", pin: seqBytes(0x20)})
	x := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.3", pin: seqBytes(0x30)})
	published, pending := uniqueZoneName("pub"), uniqueZoneName("pend")
	confirmClusterZone(t, db, seedClusterZone(t, db, x, published, "active"), 1, x)
	seedClusterZone(t, db, x, pending, "active")
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, b.ProvisionKeys(t.Context(), tx, []uuid.UUID{x}))
	require.NoError(t, tx.Commit())
	_, err = db.Exec(`UPDATE nodes SET dns_enabled = false WHERE id = $1`, x)
	require.NoError(t, err)

	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	v := readView(t, db, b, m)
	z, ok := viewZone(v, published)
	require.True(t, ok, "the confirmed zone stays in inventory")
	assert.Equal(t, x, z.PrimaryNodeID)
	_, ok = viewZone(v, pending)
	assert.False(t, ok, "an unconfirmed zone on a node without DNS is not inventory")
	assert.Contains(t, secondaryZones(t, v, d), published)
	assert.Contains(t, v.Targets(), x)
	buildValid(t, v, x) // the primary still gets its permissions

	// An unusable primary is a named error, never a silent drop.
	_, err = db.Exec(`UPDATE nodes SET ip_address = 'legacy.example.test' WHERE id = $1`, x)
	require.NoError(t, err)
	v = readView(t, db, b, m)
	_, _, err = BuildNodeSnapshot(v, d)
	require.ErrorContains(t, err, x.String())
}

// A domain whose zone would not fit, or whose name is still being removed,
// is refused before the domain is committed, so the caller sees the 409
// instead of a domain without a zone.
func TestAddDomainChecksZoneAdmission(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	existing := seedClusterDomain(t, db, h, uniqueZoneName("cap-a"), "active")
	limits := NewLimitChecker(db)
	newDomain := func(name string) *models.Domain {
		return &models.Domain{AccountID: existing.AccountID, Name: name, Type: models.DomainTypeAddon,
			DocumentRoot: "/home/test/" + name, Status: models.DomainStatusActive}
	}
	count := func(name string) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE name = $1`, name).Scan(&n))
		return n
	}

	limits.zones.maxBytes = largestWith(t, db, limits.zones, m, nil)
	full := uniqueZoneName("cap-full")
	require.ErrorIs(t, limits.AddDomain(t.Context(), newDomain(full)), ErrDNSClusterCapacity)
	assert.Zero(t, count(full), "nothing is committed")

	limits.zones.maxBytes = 0
	gone := uniqueZoneName("cap-gone")
	_, err := db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, $2, $3, $4, false, false, 'none')`, uuid.New(), gone, d, uuid.New())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_cluster_tombstones WHERE zone = $1`, gone) })
	require.ErrorIs(t, limits.AddDomain(t.Context(), newDomain(gone)), ErrZoneDeletionPending)
	assert.Zero(t, count(gone))

	fits := newDomain(uniqueZoneName("cap-fits"))
	require.NoError(t, limits.AddDomain(t.Context(), fits))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, fits.ID) })
}

// A stored key whose secret is not 32 bytes fails the view with the key
// named, before any snapshot could carry it.
func TestClusterViewRefusesShortTransferKey(t *testing.T) {
	db := clusterTestDB(t)
	b := NewClusterSnapshotBuilder(clusterTestKeyring(t))
	h, d, _ := capacityNodes(t, db)
	confirmClusterZone(t, db, seedClusterZone(t, db, h, uniqueZoneName("short"), "active"), 1, h)
	sealed, err := clusterTestKeyring(t).Encrypt(make([]byte, 16))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO dns_cluster_tsig_keys (primary_node_id, generation, secret_enc) VALUES ($1, 1, $2)`, h, sealed)
	require.NoError(t, err)
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = b.LoadView(t.Context(), tx, ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}})
	require.Error(t, err)
	name, nameErr := repo.TSIGKeyName(h, 1)
	require.NoError(t, nameErr)
	assert.Contains(t, err.Error(), name)
	assert.Contains(t, err.Error(), "16 bytes")
}

// A committed domain reserves its zone before the post-commit event runs,
// so another request cannot consume the same remaining capacity.
func TestAddDomainReservesZoneCapacityBeforeEvent(t *testing.T) {
	db := clusterTestDB(t)
	h, d, _ := capacityNodes(t, db)
	useClusterFleet(t, db, 1, h, d)
	existing := seedClusterDomain(t, db, h, uniqueZoneName("account"), "active")
	limits := NewLimitChecker(db)
	first := &models.Domain{AccountID: existing.AccountID, Name: uniqueZoneName("first"),
		Type: models.DomainTypeAddon, DocumentRoot: "/home/test/first", Status: models.DomainStatusActive}
	m := ClusterMembership{Revision: 1, Active: []uuid.UUID{h, d}}
	limits.zones.maxBytes = largestWith(t, db, limits.zones, m, &ClusterZone{Name: first.Name, PrimaryNodeID: h, Confirmed: true})
	require.NoError(t, limits.AddDomain(t.Context(), first))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE account_id = $1`, existing.AccountID) })
	second := &models.Domain{AccountID: existing.AccountID, Name: uniqueZoneName("other"),
		Type: models.DomainTypeAddon, DocumentRoot: "/home/test/other", Status: models.DomainStatusActive}
	require.ErrorIs(t, limits.AddDomain(t.Context(), second), ErrDNSClusterCapacity)
	var nameservers []string
	require.NoError(t, db.QueryRow(`SELECT nameservers FROM dns_zones WHERE domain_id = $1`, first.ID).Scan(pq.Array(&nameservers)))
	assert.NotEmpty(t, nameservers)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE name = $1`, second.Name).Scan(&count))
	assert.Zero(t, count)
}
