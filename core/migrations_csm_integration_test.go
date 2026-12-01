package core

import "testing"

// The panel stopped serving the threat-intel lookup and the agent owns the
// CSM web UI token, so their columns go. A rollback brings the columns back
// nullable, because the values they held are gone.
func TestCSMDropUnusedSecretsMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE csm_agent_secrets (
			node_id             uuid PRIMARY KEY,
			webui_token_hash    bytea NOT NULL,
			webui_token_enc     bytea NOT NULL,
			webhook_hmac_hash   bytea NOT NULL,
			webhook_hmac_enc    bytea NOT NULL,
			upstream_token_hash bytea NOT NULL UNIQUE,
			upstream_token_enc  bytea NOT NULL,
			verdict_hmac_hash   bytea NOT NULL,
			verdict_hmac_enc    bytea NOT NULL);
		INSERT INTO csm_agent_secrets VALUES
			('a0000000-0000-0000-0000-000000000001', 'w', 'w', 'h', 'h', 'u', 'u', 'v', 'v');`)

	columns := `SELECT count(*) FROM pg_attribute
		WHERE attrelid = 'pg_temp.csm_agent_secrets'::regclass AND attnum > 0 AND NOT attisdropped
		  AND attname IN ('webui_token_hash', 'webui_token_enc', 'upstream_token_hash', 'upstream_token_enc')`

	runEmbeddedMigration(t, tx, "migrations/000174_csm_drop_unused_secrets.up.sql")
	assertMigrationCount(t, tx, columns, 0)
	assertMigrationCount(t, tx, `SELECT count(*) FROM csm_agent_secrets
		WHERE webhook_hmac_enc = 'h' AND verdict_hmac_enc = 'v'`, 1)

	runEmbeddedMigration(t, tx, "migrations/000174_csm_drop_unused_secrets.down.sql")
	assertMigrationCount(t, tx, columns, 4)
	assertMigrationCount(t, tx, `SELECT count(*) FROM csm_agent_secrets
		WHERE webui_token_enc IS NULL AND upstream_token_enc IS NULL`, 1)
}

// Every finding used to open its own alert under a csm_<check> rule that
// no evaluator rule owned, so none ever resolved. The csm_finding rule
// replaces them; the old rows are closed the way an operator silence
// closes one, so their resolution is not delivered to every channel.
func TestCSMResolveLegacyAlertsMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE alerts (
			id uuid PRIMARY KEY, rule text NOT NULL, resolved_at timestamptz,
			silenced_reason text, last_notified_at timestamptz);
		INSERT INTO alerts (id, rule, resolved_at, silenced_reason, last_notified_at) VALUES
			('a0000000-0000-0000-0000-000000000001', 'csm_waf_rules', NULL, NULL, NULL),
			('a0000000-0000-0000-0000-000000000002', 'csm_finding', NULL, NULL, '2026-01-01T00:00:00Z'),
			('a0000000-0000-0000-0000-000000000003', 'csm_ssh_bruteforce', '2026-01-02T00:00:00Z', NULL, '2026-01-01T00:00:00Z'),
			('a0000000-0000-0000-0000-000000000004', 'cert_expiring', NULL, NULL, NULL),
			('a0000000-0000-0000-0000-000000000005', 'csmish', NULL, NULL, NULL);`)

	runEmbeddedMigration(t, tx, "migrations/000176_csm_resolve_legacy_alerts.up.sql")

	// Both open csm_ rows are closed and marked notified at that moment,
	// which is what keeps ListPendingNotify from delivering a resolution.
	assertMigrationCount(t, tx, `SELECT count(*) FROM alerts
		WHERE rule LIKE 'csm\_%' AND resolved_at IS NOT NULL AND silenced_reason IS NOT NULL
		  AND last_notified_at = resolved_at
		  AND id IN ('a0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-000000000002')`, 2)
	// An already resolved row keeps its own history.
	assertMigrationCount(t, tx, `SELECT count(*) FROM alerts
		WHERE id = 'a0000000-0000-0000-0000-000000000003'
		  AND resolved_at = '2026-01-02T00:00:00Z' AND silenced_reason IS NULL`, 1)
	// Other rules are untouched.
	assertMigrationCount(t, tx, `SELECT count(*) FROM alerts WHERE rule IN ('cert_expiring', 'csmish') AND resolved_at IS NULL`, 2)
}
