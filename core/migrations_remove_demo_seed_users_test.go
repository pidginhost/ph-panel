package core

import (
	"database/sql"
	"io/fs"
	"os"
	"testing"

	_ "github.com/lib/pq"
)

const (
	seedOwnerHash = "$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe"
	seedDemoHash  = "$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK"
)

func TestRemoveDemoSeedUsersMigrationPreservesRelations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000001', 'owner@example.test', 'real_owner', 'owner-hash', 'owner', 'Real Owner', 'active'),
			('00000000-0000-0000-0000-000000000002', 'admin@phpanel.local', 'admin', $1, 'owner', 'Server Admin', 'active')`, seedOwnerHash)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000000', 'compromised@example.test', 'compromised_owner', $1, 'owner', NULL, 'Compromised Owner', 'active'),
			('00000000-0000-0000-0000-000000000003', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000002', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000004', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000003', 'Demo User', 'active'),
			('00000000-0000-0000-0000-000000000005', 'customer@example.test', 'real_customer', 'customer-hash', 'account', '00000000-0000-0000-0000-000000000003', 'Real Customer', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES
			('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000003', (SELECT id FROM plans WHERE name = 'Starter'), 'demo.example.com', '/home/demo_user', 'active'),
			('10000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000005', '00000000-0000-0000-0000-000000000003', (SELECT id FROM plans WHERE name = 'Starter'), 'customer.example.test', '/home/real_customer', 'active')`)
	mustMigrationExec(t, tx, `
		INSERT INTO account_resources (account_id, value)
		VALUES
			('10000000-0000-0000-0000-000000000001', 'demo resource'),
			('10000000-0000-0000-0000-000000000002', 'customer resource');
		INSERT INTO api_tokens (user_id) VALUES
			('00000000-0000-0000-0000-000000000003'),
			('00000000-0000-0000-0000-000000000004');
		INSERT INTO audit_logs (user_id) VALUES
			('00000000-0000-0000-0000-000000000003'),
			('00000000-0000-0000-0000-000000000004');
		INSERT INTO plans (name, created_by) VALUES
			('Demo reseller plan', '00000000-0000-0000-0000-000000000003')`)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_reseller' AND status = 'suspended' AND password_hash <> '"+seedDemoHash+"'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_user' AND status = 'suspended' AND password_hash <> '"+seedDemoHash+"'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts WHERE id = '10000000-0000-0000-0000-000000000001' AND reseller_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM account_resources WHERE value = 'demo resource'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts WHERE id = '10000000-0000-0000-0000-000000000002' AND reseller_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM account_resources WHERE value = 'customer resource'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_user' AND parent_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'real_customer' AND parent_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM plans WHERE name = 'Demo reseller plan' AND created_by = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'compromised_owner' AND password_hash <> '"+seedDemoHash+"' AND status = 'suspended'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM api_tokens", 2)
	assertMigrationCount(t, tx, "SELECT count(*) FROM audit_logs WHERE user_id IS NULL", 0)
	assertMigrationCount(t, tx, "SELECT count(*) FROM audit_logs WHERE user_id = '00000000-0000-0000-0000-000000000003'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM audit_logs WHERE user_id = '00000000-0000-0000-0000-000000000004'", 1)
}

func TestRemoveDemoSeedUsersMigrationDeletesUnusedSeedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'owner@example.test', 'real_owner', 'owner-hash', 'owner', 'Real Owner', 'active')`)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000002', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000001', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000003', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000002', 'Demo User', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', (SELECT id FROM plans WHERE name = 'Starter'), 'demo.example.com', '/home/demo_user', 'active')`)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts", 0)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username IN ('demo_reseller', 'demo_user')", 0)
}

func TestRemoveDemoSeedUsersMigrationDisablesRepurposedLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000001', 'operator@example.test', 'demo_reseller', $1, 'owner', 'Real Operator', 'active'),
			('00000000-0000-0000-0000-000000000002', 'renamed@example.test', 'renamed_demo', $1, 'owner', 'Renamed Operator', 'active')`, seedDemoHash)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username IN ('demo_reseller', 'renamed_demo')", 2)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE password_hash = '"+seedDemoHash+"' OR status = 'active'", 0)
}

func TestRemoveDemoSeedUsersMigrationPreservesModifiedDemoAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'owner@example.test', 'real_owner', 'owner-hash', 'owner', 'Real Owner', 'active')`)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000002', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000001', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000003', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000002', 'Demo User', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status, node_id)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', (SELECT id FROM plans WHERE name = 'Starter'), 'demo.example.com', '/home/demo_user', 'active', '30000000-0000-0000-0000-000000000001')`)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts WHERE id = '10000000-0000-0000-0000-000000000001' AND reseller_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_reseller'", 0)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_user' AND parent_id = '00000000-0000-0000-0000-000000000001'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_user' AND (password_hash = '"+seedDemoHash+"' OR status = 'active')", 0)
}

func TestRemoveDemoSeedUsersMigrationPreservesReassignedDemoAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'owner@example.test', 'real_owner', 'owner-hash', 'owner', 'Real Owner', 'active')`)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000002', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000001', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000003', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000002', 'Demo User', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `INSERT INTO plans (name) VALUES ('Operator plan')`)
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', (SELECT id FROM plans WHERE name = 'Operator plan'), 'demo.example.com', '/home/demo_user', 'active')`)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts WHERE id = '10000000-0000-0000-0000-000000000001' AND plan_id = (SELECT id FROM plans WHERE name = 'Operator plan')", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'demo_user' AND password_hash <> '"+seedDemoHash+"' AND status = 'suspended'", 1)
}

func TestSeedOwnerCleanupDoesNotBlockDemoCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'admin@phpanel.local', 'admin', $1, 'owner', 'Server Admin', 'active')`, seedOwnerHash)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000002', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000001', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000003', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000002', 'Demo User', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', (SELECT id FROM plans WHERE name = 'Starter'), 'demo.example.com', '/home/demo_user', 'active')`)

	runEmbeddedMigration(t, tx, "migrations/000073_remove_seed_owner.up.sql")
	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE password_hash IN ('"+seedOwnerHash+"', '"+seedDemoHash+"')", 0)
}

func TestLegacyDemoSeedRollbackDisablesPublishedCredential(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000001', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000002', 'user@demo.local', 'demo_user', $1, 'account', 'Demo User', 'active')`, seedDemoHash)

	runEmbeddedMigration(t, tx, "migrations/000014_seed_demo_users.down.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE password_hash = '"+seedDemoHash+"' OR status = 'active'", 0)
}

func TestLegacyOwnerSeedRollbackPreservesReferencedPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000001', 'admin@phpanel.local', 'admin', $1, 'owner', 'Server Admin', 'active'),
			('00000000-0000-0000-0000-000000000002', 'customer@example.test', 'customer', 'customer-hash', 'account', 'Customer', 'active')`, seedOwnerHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000001', (SELECT id FROM plans WHERE name = 'Starter'), 'customer.example.test', '/home/customer', 'active')`)

	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.down.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM plans WHERE name = 'Starter'", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts WHERE id = '10000000-0000-0000-0000-000000000001' AND plan_id IS NOT NULL", 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username = 'admin' AND password_hash <> '"+seedOwnerHash+"' AND status = 'suspended'", 1)
}

func TestLegacyOwnerSeedRollbackRemovesUnusedPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.down.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM plans WHERE name = 'Starter'", 0)
}

func openMigrationTestTx(t *testing.T) *sql.Tx {
	t.Helper()
	tx := beginMigrationTestTx(t)
	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE users (
			id uuid PRIMARY KEY,
			email text NOT NULL UNIQUE,
			username text NOT NULL UNIQUE,
			password_hash text NOT NULL,
			role text NOT NULL,
			parent_id uuid REFERENCES users(id),
			display_name text,
			status text NOT NULL,
			last_login_at timestamptz,
			plan_id uuid,
			totp_secret text,
			totp_enabled boolean NOT NULL DEFAULT false,
			backup_codes text[],
			allowed_node_ids uuid[],
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE TEMP TABLE plans (
			id uuid UNIQUE DEFAULT gen_random_uuid(),
			name text PRIMARY KEY,
			description text,
			disk_space_mb bigint NOT NULL DEFAULT 0,
			bandwidth_mb bigint NOT NULL DEFAULT 0,
			memory_mb int NOT NULL DEFAULT 0,
			cpu_cores int NOT NULL DEFAULT 0,
			max_domains int NOT NULL DEFAULT 1,
			max_subdomains int NOT NULL DEFAULT 5,
			max_parked_domains int NOT NULL DEFAULT 0,
			max_email_accounts int NOT NULL DEFAULT 5,
			max_email_forwarders int NOT NULL DEFAULT 10,
			max_email_lists int NOT NULL DEFAULT 0,
			email_quota_mb int NOT NULL DEFAULT 250,
			max_databases int NOT NULL DEFAULT 1,
			max_database_users int NOT NULL DEFAULT 1,
			max_ftp_accounts int NOT NULL DEFAULT 2,
			apps_enabled text[] NOT NULL DEFAULT '{}',
			is_default boolean NOT NULL DEFAULT false,
			created_by uuid REFERENCES users(id),
			cpu_limit int NOT NULL DEFAULT 800,
			pmem_mb int NOT NULL DEFAULT 6144,
			vmem_mb int NOT NULL DEFAULT 0,
			max_entry_procs int NOT NULL DEFAULT 40,
			nproc int NOT NULL DEFAULT 200,
			io_limit int NOT NULL DEFAULT 0,
			iops_limit int NOT NULL DEFAULT 1024,
			inodes_soft int NOT NULL DEFAULT 0,
			inodes_hard int NOT NULL DEFAULT 0,
			mysql_cpu_limit int NOT NULL DEFAULT 0,
			mysql_io_limit int NOT NULL DEFAULT 0,
			dedicated_ip boolean NOT NULL DEFAULT false,
			outbound_mail_per_hour int NOT NULL DEFAULT 0,
			redis_max_memory_mb int NOT NULL DEFAULT 0,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE TEMP TABLE accounts (
			id uuid PRIMARY KEY,
			user_id uuid NOT NULL REFERENCES users(id),
			reseller_id uuid NOT NULL REFERENCES users(id),
			plan_id uuid REFERENCES plans(id),
			main_domain text,
			home_dir text,
			status text NOT NULL,
			node_id uuid,
			db_cluster_id uuid,
			disk_used_mb bigint NOT NULL DEFAULT 0,
			bandwidth_used_mb bigint NOT NULL DEFAULT 0,
			cpu_pct_5min double precision NOT NULL DEFAULT 0,
			concurrent_procs int NOT NULL DEFAULT 0,
			error_count_5min int NOT NULL DEFAULT 0,
			memory_used_mb bigint NOT NULL DEFAULT 0,
			memory_limit_mb bigint NOT NULL DEFAULT 0,
			override_disk_space_mb bigint,
			override_bandwidth_mb bigint,
			override_max_domains int,
			override_max_subdomains int,
			override_max_email_accounts int,
			override_max_databases int,
			override_redis_max_memory_mb int,
			redis_used_mb bigint NOT NULL DEFAULT 0,
			runtime_name text NOT NULL DEFAULT 'php',
			runtime_version text NOT NULL DEFAULT '8.4',
			php_ini_overrides jsonb NOT NULL DEFAULT '{}',
			spam_filter_mode text NOT NULL DEFAULT 'standard',
			spam_subject_prefix text NOT NULL DEFAULT '[SPAM]',
			spam_allowlist text[] NOT NULL DEFAULT '{}',
			spam_blocklist text[] NOT NULL DEFAULT '{}',
			spam_score_threshold double precision NOT NULL DEFAULT 0,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE TEMP TABLE account_resources (
			account_id uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			value text NOT NULL
		);
		CREATE TEMP TABLE api_tokens (
			user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE
		);
		CREATE TEMP TABLE preferences (
			user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE
		);
		CREATE TEMP TABLE whitelabel_settings (
			user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE
		);
		CREATE TEMP TABLE audit_logs (
			user_id uuid REFERENCES users(id) ON DELETE SET NULL
		)`)
	return tx
}

// beginMigrationTestTx opens a transaction that every migration test rolls
// back, so TEMP tables created in it shadow the real schema and vanish
// afterwards.
func beginMigrationTestTx(t *testing.T) *sql.Tx {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(t.Context()); err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin migration test transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func runEmbeddedMigration(t *testing.T, tx *sql.Tx, name string) {
	t.Helper()
	body, err := fs.ReadFile(MigrationsFS, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	mustMigrationExec(t, tx, string(body))
}

func mustMigrationExec(t *testing.T, tx *sql.Tx, query string, args ...any) {
	t.Helper()
	if _, err := tx.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("execute migration fixture: %v", err)
	}
}

func assertMigrationCount(t *testing.T, tx *sql.Tx, query string, want int) {
	t.Helper()
	var got int
	if err := tx.QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatalf("query migration result: %v", err)
	}
	if got != want {
		t.Fatalf("migration result count = %d, want %d", got, want)
	}
}

// The published credential was first mitigated in place by suspending
// both seed rows, which also moved updated_at. Cleanup still has to
// remove them: suspension is our own mitigation, not evidence that an
// operator repurposed the identity. last_login_at and the dependency
// checks are what prove the row is unused.
func TestRemoveDemoSeedUsersMigrationRemovesPreviouslySuspendedSeedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, display_name, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'owner@example.test', 'real_owner', 'owner-hash', 'owner', 'Real Owner', 'active')`)
	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role, parent_id, display_name, status)
		VALUES
			('00000000-0000-0000-0000-000000000002', 'reseller@demo.local', 'demo_reseller', $1, 'reseller', '00000000-0000-0000-0000-000000000001', 'Demo Reseller', 'active'),
			('00000000-0000-0000-0000-000000000003', 'user@demo.local', 'demo_user', $1, 'account', '00000000-0000-0000-0000-000000000002', 'Demo User', 'active')`, seedDemoHash)
	runEmbeddedMigration(t, tx, "migrations/000012_seed_owner.up.sql")
	mustMigrationExec(t, tx, `
		INSERT INTO accounts (id, user_id, reseller_id, plan_id, main_domain, home_dir, status)
		VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', (SELECT id FROM plans WHERE name = 'Starter'), 'demo.example.com', '/home/demo_user', 'active')`)
	mustMigrationExec(t, tx, `
		UPDATE users
		   SET status = 'suspended',
		       updated_at = created_at + interval '1 hour'
		 WHERE username IN ('demo_reseller', 'demo_user')`)

	runEmbeddedMigration(t, tx, "migrations/000149_remove_demo_seed_users.up.sql")

	assertMigrationCount(t, tx, "SELECT count(*) FROM users WHERE username IN ('demo_reseller', 'demo_user')", 0)
	assertMigrationCount(t, tx, "SELECT count(*) FROM accounts", 0)
}
