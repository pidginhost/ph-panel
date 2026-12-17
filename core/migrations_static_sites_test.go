package core

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	staticSitesUp   = "migrations/000196_static_sites.up.sql"
	staticSitesDown = "migrations/000196_static_sites.down.sql"
)

// beginStaticSitesMigrationTx shadows users, accounts and domains with
// temporary tables in their shape before the migration. pg_temp comes first
// in the search path, so the tables the migration creates are temporary too
// and may reference the shadows.
func beginStaticSitesMigrationTx(t *testing.T) *sql.Tx {
	t.Helper()
	tx := beginMigrationTestTx(t)
	mustMigrationExec(t, tx, `
		SET LOCAL search_path = pg_temp, public;
		CREATE TEMP TABLE users (id uuid PRIMARY KEY);
		CREATE TEMP TABLE accounts (
			id       uuid PRIMARY KEY,
			home_dir varchar(500) NOT NULL DEFAULT '',
			status   text NOT NULL DEFAULT 'active');
		CREATE TEMP TABLE domains (
			id            uuid PRIMARY KEY,
			account_id    uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			name          varchar(255) NOT NULL,
			type          public.domain_type NOT NULL DEFAULT 'addon',
			document_root varchar(500),
			status        text NOT NULL DEFAULT 'active',
			updated_at    timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z');`)
	return tx
}

// A parked domain gets the main or addon domain of its account that serves
// the same folder, but only when exactly one does. Folders are compared the
// way the node resolves them: an absolute path inside the home is the same
// folder as the relative one, and a trailing slash changes nothing. The first
// domain of an account is stored as an addon with an absolute root, which is
// the case most parked domains point at.
func TestStaticSitesMigrationLinksParkedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginStaticSitesMigrationTx(t)
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, home_dir) VALUES
			('a0000000-0000-0000-0000-00000000000a', '/home/alice'),
			('a0000000-0000-0000-0000-00000000000b', '/home/bob'),
			('a0000000-0000-0000-0000-00000000000c', '/home/carol/'),
			('a0000000-0000-0000-0000-00000000000d', '');
		INSERT INTO domains (id, account_id, name, type, document_root, status) VALUES
			-- alice: her first domain, as account creation stores it.
			('d0000000-0000-0000-0000-0000000000a1', 'a0000000-0000-0000-0000-00000000000a', 'alice.test', 'addon', '/home/alice/public_html', 'active'),
			('d0000000-0000-0000-0000-0000000000a2', 'a0000000-0000-0000-0000-00000000000a', 'shop.test', 'addon', 'sites/shop/', 'active'),
			-- Two live sites share a folder: no parked domain may guess.
			('d0000000-0000-0000-0000-0000000000a3', 'a0000000-0000-0000-0000-00000000000a', 'shared-1.test', 'addon', 'shared', 'active'),
			('d0000000-0000-0000-0000-0000000000a4', 'a0000000-0000-0000-0000-00000000000a', 'shared-2.test', 'addon', '/home/alice/shared', 'suspended'),
			-- A deleted site neither serves a folder nor makes one ambiguous.
			('d0000000-0000-0000-0000-0000000000a5', 'a0000000-0000-0000-0000-00000000000a', 'gone.test', 'addon', 'gone', 'deleted'),
			('d0000000-0000-0000-0000-0000000000a6', 'a0000000-0000-0000-0000-00000000000a', 'solo.test', 'addon', 'solo', 'active'),
			('d0000000-0000-0000-0000-0000000000a7', 'a0000000-0000-0000-0000-00000000000a', 'solo-old.test', 'addon', 'solo', 'deleted'),
			-- Only main and addon domains are targets.
			('d0000000-0000-0000-0000-0000000000a8', 'a0000000-0000-0000-0000-00000000000a', 'sub.alice.test', 'subdomain', 'sub', 'active'),
			('d0000000-0000-0000-0000-0000000000b1', 'a0000000-0000-0000-0000-00000000000b', 'bob.test', 'addon', 'blog', 'active'),
			('d0000000-0000-0000-0000-0000000000c1', 'a0000000-0000-0000-0000-00000000000c', 'carol.test', 'main', '/home/carol/public_html', 'active'),
			('d0000000-0000-0000-0000-0000000000d1', 'a0000000-0000-0000-0000-00000000000d', 'dave.test', 'addon', 'public_html', 'active');
		INSERT INTO domains (id, account_id, name, type, document_root, status) VALUES
			('e0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'p-relative.test', 'parked', 'public_html', 'active'),
			('e0000000-0000-0000-0000-000000000002', 'a0000000-0000-0000-0000-00000000000a', 'p-slash.test', 'parked', '/home/alice/public_html/', 'active'),
			('e0000000-0000-0000-0000-000000000003', 'a0000000-0000-0000-0000-00000000000a', 'p-blank.test', 'parked', '', 'active'),
			('e0000000-0000-0000-0000-000000000004', 'a0000000-0000-0000-0000-00000000000a', 'p-shop.test', 'parked', '/home/alice/sites/shop', 'active'),
			('e0000000-0000-0000-0000-000000000005', 'a0000000-0000-0000-0000-00000000000a', 'p-double.test', 'parked', 'sites//shop', 'active'),
			('e0000000-0000-0000-0000-000000000006', 'a0000000-0000-0000-0000-00000000000a', 'p-shared.test', 'parked', 'shared/', 'active'),
			('e0000000-0000-0000-0000-000000000007', 'a0000000-0000-0000-0000-00000000000a', 'p-nowhere.test', 'parked', 'nowhere', 'active'),
			('e0000000-0000-0000-0000-000000000008', 'a0000000-0000-0000-0000-00000000000a', 'p-gone.test', 'parked', 'gone', 'active'),
			('e0000000-0000-0000-0000-000000000009', 'a0000000-0000-0000-0000-00000000000a', 'p-solo.test', 'parked', 'solo', 'active'),
			('e0000000-0000-0000-0000-000000000010', 'a0000000-0000-0000-0000-00000000000a', 'p-sub.test', 'parked', 'sub', 'active'),
			-- Another account's site in the same relative folder is not this one's.
			('e0000000-0000-0000-0000-000000000011', 'a0000000-0000-0000-0000-00000000000a', 'p-blog.test', 'parked', 'blog', 'active'),
			('e0000000-0000-0000-0000-000000000012', 'a0000000-0000-0000-0000-00000000000a', 'p-deleted.test', 'parked', 'public_html', 'deleted'),
			('e0000000-0000-0000-0000-000000000013', 'a0000000-0000-0000-0000-00000000000c', 'p-carol.test', 'parked', 'public_html/', 'active'),
			('e0000000-0000-0000-0000-000000000014', 'a0000000-0000-0000-0000-00000000000d', 'p-dave.test', 'parked', '/public_html/', 'active'),
			('e0000000-0000-0000-0000-000000000015', 'a0000000-0000-0000-0000-00000000000d', 'p-dave-2.test', 'parked', 'public_html/', 'active');`)

	runEmbeddedMigration(t, tx, staticSitesUp)

	want := map[string]string{
		"p-relative.test": "alice.test",
		"p-slash.test":    "alice.test",
		"p-blank.test":    "alice.test",
		"p-shop.test":     "shop.test",
		"p-double.test":   "shop.test",
		"p-shared.test":   "",
		"p-nowhere.test":  "",
		"p-gone.test":     "",
		"p-solo.test":     "solo.test",
		"p-sub.test":      "",
		"p-blog.test":     "",
		"p-deleted.test":  "",
		"p-carol.test":    "carol.test",
		// Without a home an absolute path stays absolute.
		"p-dave.test":   "",
		"p-dave-2.test": "dave.test",
	}
	rows, err := tx.QueryContext(t.Context(), `
		SELECT p.name, coalesce(t.name, '') FROM domains p
		  LEFT JOIN domains t ON t.id = p.alias_target_domain_id
		 WHERE p.type = 'parked'`)
	if err != nil {
		t.Fatalf("read parked targets: %v", err)
	}
	defer rows.Close() //nolint:errcheck
	got := map[string]string{}
	for rows.Next() {
		var name, target string
		if err := rows.Scan(&name, &target); err != nil {
			t.Fatalf("scan parked target: %v", err)
		}
		got[name] = target
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read parked targets: %v", err)
	}
	for name, target := range want {
		if got[name] != target {
			t.Errorf("%s points at %q, want %q", name, got[name], target)
		}
	}
	if len(got) != len(want) {
		t.Errorf("read %d parked domains, want %d", len(got), len(want))
	}
	// Domains created later are linked by models.ParkedTargets; it must
	// agree with the migration on every case.
	for name, target := range goParkedTargets(t, tx) {
		if want[name] != target {
			t.Errorf("models.ParkedTargets points %s at %q, want %q", name, target, want[name])
		}
	}
	// Only the new column changes: folders, other rows and their times stay.
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE alias_target_domain_id IS NOT NULL AND type <> 'parked'`, 0)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE updated_at <> '2026-01-01T00:00:00Z'`, 0)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE name = 'p-slash.test' AND document_root = '/home/alice/public_html/'`, 1)
}

// Only a parked domain has a target, never itself. Removing the target
// leaves the parked domain with its folder; removing a domain takes its
// static site and deploys with it.
func TestStaticSitesMigrationConstraints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginStaticSitesMigrationTx(t)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id) VALUES ('f0000000-0000-0000-0000-000000000001');
		INSERT INTO accounts (id, home_dir) VALUES ('a0000000-0000-0000-0000-00000000000a', '/home/alice');
		INSERT INTO domains (id, account_id, name, type, document_root) VALUES
			('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'alice.test', 'addon', 'sites/alice'),
			('d0000000-0000-0000-0000-000000000002', 'a0000000-0000-0000-0000-00000000000a', 'other.test', 'addon', 'sites/other'),
			('e0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'parked.test', 'parked', 'sites/alice');`)
	runEmbeddedMigration(t, tx, staticSitesUp)

	refused := func(name, constraint, query string) {
		t.Helper()
		mustMigrationExec(t, tx, `SAVEPOINT refused`)
		_, err := tx.ExecContext(t.Context(), query)
		var pqErr *pq.Error
		if !errors.As(err, &pqErr) || pqErr.Constraint != constraint {
			t.Errorf("%s: got %v, want a violation of %s", name, err, constraint)
		}
		mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT refused`)
	}
	refused("an addon with a target", "domains_alias_target_parked", `UPDATE domains SET alias_target_domain_id = 'd0000000-0000-0000-0000-000000000002'
		WHERE id = 'd0000000-0000-0000-0000-000000000001'`)
	refused("a parked domain pointing at itself", "domains_alias_target_parked", `UPDATE domains SET alias_target_domain_id = id
		WHERE id = 'e0000000-0000-0000-0000-000000000001'`)
	refused("an unknown SPA mode", "static_sites_spa_mode_check", `INSERT INTO static_sites (domain_id, spa_mode) VALUES ('d0000000-0000-0000-0000-000000000002', 'maybe')`)

	deploy := func(id, state string) string {
		return `INSERT INTO static_deploys (id, domain_id, account_id, state, ticket_hash, ticket_expires_at, status_expires_at, source)
			VALUES ('` + id + `', 'd0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', '` + state + `',
			        sha256('ticket'), NOW() + interval '1 hour', NOW() + interval '1 day', 'session')`
	}
	refused("an unknown state", "static_deploys_state_check", `INSERT INTO static_deploys (domain_id, account_id, state, ticket_hash,
		ticket_expires_at, status_expires_at, source, finish_seq, finished_at)
		VALUES ('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'running', sha256('s'),
		        NOW(), NOW(), 'session', 1, NOW())`)
	refused("an applying deploy without a finish", "static_deploys_finish_state", deploy("c0000000-0000-0000-0000-000000000001", "applying"))
	refused("a short ticket hash", "static_deploys_ticket_hash_check", `INSERT INTO static_deploys (domain_id, account_id, ticket_hash, ticket_expires_at, status_expires_at, source)
		VALUES ('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', '\x01', NOW(), NOW(), 'session')`)
	refused("an API token deploy without its token", "static_deploys_token_source", `INSERT INTO static_deploys (domain_id, account_id, ticket_hash, ticket_expires_at, status_expires_at, source)
		VALUES ('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', sha256('t'), NOW(), NOW(), 'api_token')`)
	refused("a claim without its time", "static_deploys_claim_pair", `INSERT INTO static_deploys (domain_id, account_id, ticket_hash, ticket_expires_at, status_expires_at, source, claimed_by)
		VALUES ('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', sha256('c'), NOW(), NOW(), 'session', 'runner')`)
	refused("a duplicate ticket", "static_deploys_ticket_hash_key", deploy("c0000000-0000-0000-0000-000000000001", "pending")+`;`+
		deploy("c0000000-0000-0000-0000-000000000002", "pending"))

	mustMigrationExec(t, tx, `
		UPDATE domains SET alias_target_domain_id = 'd0000000-0000-0000-0000-000000000001'
		 WHERE id = 'e0000000-0000-0000-0000-000000000001';
		INSERT INTO static_sites (domain_id) VALUES ('d0000000-0000-0000-0000-000000000001');
		INSERT INTO static_deploys (id, domain_id, account_id, state, ticket_hash, ticket_expires_at, status_expires_at,
		                            source, finish_seq, finished_at, created_by)
		VALUES ('c0000000-0000-0000-0000-000000000001', 'd0000000-0000-0000-0000-000000000001',
		        'a0000000-0000-0000-0000-00000000000a', 'applying', sha256('a'), NOW() + interval '1 hour',
		        NOW() + interval '1 day', 'session', nextval('static_deploys_finish_seq'), NOW(),
		        'f0000000-0000-0000-0000-000000000001');
		DELETE FROM users WHERE id = 'f0000000-0000-0000-0000-000000000001';`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_sites WHERE spa_mode = 'auto' AND NOT confirmed
		AND previous_document_root IS NULL AND active_release IS NULL`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_deploys WHERE created_by IS NULL AND notices = '[]'::jsonb`, 1)

	mustMigrationExec(t, tx, `DELETE FROM domains WHERE id = 'd0000000-0000-0000-0000-000000000001'`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains
		WHERE id = 'e0000000-0000-0000-0000-000000000001' AND alias_target_domain_id IS NULL AND document_root = 'sites/alice'`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_sites`, 0)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_deploys`, 0)
}

// The down migration leaves the schema exactly as it found it.
func TestStaticSitesMigrationDownRemovesEverything(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginStaticSitesMigrationTx(t)
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, home_dir) VALUES ('a0000000-0000-0000-0000-00000000000a', '/home/alice');
		INSERT INTO domains (id, account_id, name, type, document_root) VALUES
			('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'alice.test', 'addon', 'public_html'),
			('e0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-00000000000a', 'parked.test', 'parked', 'public_html');`)
	schema := func() string {
		t.Helper()
		var objects, columns, constraints string
		if err := tx.QueryRowContext(t.Context(), `
			SELECT
			  (SELECT string_agg(relname || ':' || relkind::text, ',' ORDER BY relname)
			     FROM pg_class WHERE relnamespace = pg_my_temp_schema()),
			  (SELECT string_agg(c.relname || '.' || a.attname || ':' || format_type(a.atttypid, a.atttypmod), ',' ORDER BY c.relname, a.attnum)
			     FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
			    WHERE c.relnamespace = pg_my_temp_schema() AND a.attnum > 0 AND NOT a.attisdropped),
			  (SELECT coalesce(string_agg(conname || ':' || pg_get_constraintdef(oid), ',' ORDER BY conname), '')
			     FROM pg_constraint WHERE connamespace = pg_my_temp_schema())`).Scan(&objects, &columns, &constraints); err != nil {
			t.Fatalf("read schema: %v", err)
		}
		return objects + "\n" + columns + "\n" + constraints
	}
	before := schema()

	runEmbeddedMigration(t, tx, staticSitesUp)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE alias_target_domain_id IS NOT NULL`, 1)
	if schema() == before {
		t.Fatal("the up migration changed nothing")
	}
	runEmbeddedMigration(t, tx, staticSitesDown)

	if after := schema(); after != before {
		t.Errorf("schema after down:\n%s\nwant:\n%s", after, before)
	}
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE document_root = 'public_html'`, 2)
}

// goParkedTargets applies models.ParkedTargets to the rows of tx and returns
// the name of each live parked domain with the name of its target, or "".
func goParkedTargets(t *testing.T, tx *sql.Tx) map[string]string {
	t.Helper()
	homes := map[uuid.UUID]string{}
	accounts, err := tx.QueryContext(t.Context(), `SELECT id, home_dir FROM accounts`)
	if err != nil {
		t.Fatalf("read accounts: %v", err)
	}
	defer accounts.Close() //nolint:errcheck
	for accounts.Next() {
		var id uuid.UUID
		var home string
		if err := accounts.Scan(&id, &home); err != nil {
			t.Fatalf("scan account: %v", err)
		}
		homes[id] = home
	}
	byAccount := map[uuid.UUID][]models.Domain{}
	names := map[uuid.UUID]string{}
	rows, err := tx.QueryContext(t.Context(), `SELECT id, account_id, name, type::text, coalesce(document_root, ''), status FROM domains`)
	if err != nil {
		t.Fatalf("read domains: %v", err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var d models.Domain
		if err := rows.Scan(&d.ID, &d.AccountID, &d.Name, &d.Type, &d.DocumentRoot, &d.Status); err != nil {
			t.Fatalf("scan domain: %v", err)
		}
		byAccount[d.AccountID] = append(byAccount[d.AccountID], d)
		names[d.ID] = d.Name
	}
	got := map[string]string{}
	for account, domains := range byAccount {
		targets := models.ParkedTargets(homes[account], domains)
		for _, d := range domains {
			if d.Type == models.DomainTypeParked && d.Status != models.DomainStatusDeleted {
				got[d.Name] = names[targets[d.ID]]
			}
		}
	}
	return got
}
