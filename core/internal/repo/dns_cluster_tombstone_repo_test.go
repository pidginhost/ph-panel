package repo_test

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/idna"

	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestClusterDeletionMigrationUpDownUp applies every migration to an
// empty database, rolls 000190 back and applies it again, and checks
// that a recorded deletion is immutable and has no foreign keys.
func TestClusterDeletionMigrationUpDownUp(t *testing.T) {
	admin := tsigDB(t)
	name := "phpanel_b6mig_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	_, err := admin.Exec(`CREATE DATABASE ` + name)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`) })
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		base = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	dir := filepath.Join("..", "..", "migrations")
	require.NoError(t, coredb.RunMigrations(u.String(), os.DirFS(dir)))
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	exists := func() bool {
		var ok bool
		require.NoError(t, db.QueryRow(`SELECT to_regclass('dns_cluster_tombstones') IS NOT NULL`).Scan(&ok))
		return ok
	}
	run := func(file string) {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		_, err = db.Exec(string(body))
		require.NoError(t, err, file)
	}
	require.True(t, exists())
	run("000190_dns_cluster_tombstones.down.sql")
	require.False(t, exists())
	run("000190_dns_cluster_tombstones.up.sql")
	require.True(t, exists())

	var fks int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'dns_cluster_tombstones'::regclass AND contype = 'f'`).Scan(&fks))
	assert.Zero(t, fks, "no cascade can remove a pending deletion")

	deletion, node := uuid.New(), uuid.New()
	_, err = db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'gone.example.com', $2, $3, true, false, 'pending')`, deletion, node, uuid.New())
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET zone = 'other.example.com' WHERE deletion_id = $1`, deletion)
	require.Error(t, err, "what was deleted never changes")
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE deletion_id = $1`, deletion)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NULL WHERE deletion_id = $1`, deletion)
	require.Error(t, err, "an acknowledgement is final")
	_, err = db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'gone.example.com', $2, $3, false, false, 'none')`, deletion, node, uuid.New())
	require.Error(t, err, "one row per deletion and node")
}

// A zone with a record at a fleet nameserver's name cannot be deleted, also
// when no node ever joined the DNS cluster. A parent zone without one can:
// anyone may add the parent before the panel hosts it.
func TestRecordZoneDeletionsKeepsNameserverZones(t *testing.T) {
	db := tsigDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.Exec(query, args...)
		require.NoError(t, err, query)
	}
	exec(`UPDATE dns_cluster_node_state SET desired_generation = 0`)
	exec(`DELETE FROM system_settings WHERE key = 'dns.nameservers'`)
	user, account := uuid.New(), uuid.New()
	exec(`INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		user, "nszone-"+user.String()[:8], user.String()+"@example.test")
	exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain) VALUES ($1, $2, $2, 'active', 'x.test')`, account, user)
	label := "nszone" + uuid.NewString()[:8]
	add := func(name string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, 'x')`, id, account, name)
		exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, id)
		return id
	}
	record := func(domain uuid.UUID, recType, name string) {
		t.Helper()
		exec(`INSERT INTO dns_records (zone_id, type, name, content, ttl) SELECT id, $2, $3, 'x', 300 FROM dns_zones WHERE domain_id = $1`,
			domain, recType, name)
	}
	remove := func(domain, account uuid.UUID) error {
		return repo.RecordZoneDeletions(t.Context(), tx, domain, account, account != uuid.Nil)
	}
	unicodeName, err := idna.Lookup.ToASCII("bücher" + label + ".test")
	require.NoError(t, err)
	require.Contains(t, unicodeName, "xn--")

	parent := add(label + ".test")
	record(parent, "A", "ns1.dns")
	require.NoError(t, remove(parent, uuid.Nil), "fleet unset")
	exec(`DELETE FROM dns_records WHERE name = 'ns1.dns'`)
	exec(`INSERT INTO system_settings (key, value) VALUES ('dns.nameservers', $1)`,
		`{"version":1,"revision":1,"entries":[{"name":"NS1.DNS.`+strings.ToUpper(label)+`.test."},{"name":"ns2.`+label+
			`.test"},{"name":"ns1.`+unicodeName+`"},{"name":"ns1.ws`+label+`.test"}]}`)

	sibling := add("x" + label + ".test")
	record(sibling, "A", "ns1.dns")
	record(sibling, "A", "ns1.dns."+label+".test.")
	for _, name := range []string{"@", "www", "dns", "xns1.dns", "ns1", "ns1.dns.other.test."} {
		record(parent, "A", name)
	}
	require.NoError(t, remove(parent, uuid.Nil), "a parent without the nameserver's record")
	require.NoError(t, remove(sibling, uuid.Nil))
	require.NoError(t, remove(uuid.Nil, account), "an account without the nameserver's record")

	refused := func(domain uuid.UUID, recType, name string) {
		t.Helper()
		record(domain, recType, name)
		require.ErrorIs(t, remove(domain, uuid.Nil), repo.ErrZoneHoldsNameservers, "%s %s", recType, name)
		require.ErrorIs(t, remove(uuid.Nil, account), repo.ErrZoneHoldsNameservers, "%s %s", recType, name)
		exec(`DELETE FROM dns_records WHERE name = $1 AND zone_id = (SELECT id FROM dns_zones WHERE domain_id = $2)`, name, domain)
		require.NoError(t, remove(domain, uuid.Nil), "%s %s removed", recType, name)
	}
	full := "ns1.dns." + label + ".test"
	for _, name := range []string{"ns1.dns", "NS1.Dns", full + ".", full, strings.ToUpper(full) + ".", `\110s1.dns`} {
		refused(parent, "A", name)
	}
	refused(parent, "TXT", "ns2")
	refused(add("ns2."+label+".test"), "AAAA", "@")
	// Rows that predate name validation.
	refused(add("Bücher"+label+".test"), "A", "ns1")
	refused(add(" WS"+label+".test. "), "A", "ns1")

	exec(`UPDATE system_settings SET value = '{' WHERE key = 'dns.nameservers'`)
	require.Error(t, remove(parent, uuid.Nil), "an unreadable setting refuses")
}
