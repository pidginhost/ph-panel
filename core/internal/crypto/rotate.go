package crypto

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RotationPlan enumerates every (table, pk-column, ciphertext-column)
// triple in the panel schema that depends on the AES-256-GCM
// ENCRYPTION_KEY. Adding a new encrypted column anywhere in the
// codebase REQUIRES adding the row here — otherwise the
// rotate-encryption-key tool will silently leave that column
// readable only with the old key.
//
// `nullable` flips the predicate from `IS NOT NULL` to nothing; we
// always select on `WHERE col IS NOT NULL` for safety, but keeping
// the field documents which schemas treat the column as required.
type rotationTable struct {
	name      string
	pkColumn  string
	encColumn string
	nullable  bool
}

// RotationPlan returns the canonical list of encrypted columns. It
// is exported as a function (not a var) so tests can compare
// against a fresh slice and accidental mutation can't poison
// production rotations.
func RotationPlan() []rotationTable {
	return []rotationTable{
		{name: "pki_material", pkColumn: "kind", encColumn: "private_key_encrypted", nullable: false},
		{name: "providers", pkColumn: "id", encColumn: "credentials_enc", nullable: false},
		{name: "alert_channels", pkColumn: "id", encColumn: "config_enc", nullable: false},
		{name: "app_connections", pkColumn: "id", encColumn: "credentials_enc", nullable: true},
		{name: "domains", pkColumn: "id", encColumn: "custom_cert_encrypted", nullable: true},
		{name: "domains", pkColumn: "id", encColumn: "custom_key_encrypted", nullable: true},
		{name: "csm_agent_secrets", pkColumn: "node_id", encColumn: "webhook_hmac_enc", nullable: false},
		{name: "csm_agent_secrets", pkColumn: "node_id", encColumn: "verdict_hmac_enc", nullable: false},
		{name: "backup_configs", pkColumn: "node_id", encColumn: "s3_access_key_enc", nullable: true},
		{name: "backup_configs", pkColumn: "node_id", encColumn: "s3_secret_key_enc", nullable: true},
		{name: "backup_configs", pkColumn: "node_id", encColumn: "repo_passphrase_enc", nullable: true},
		{name: "webhook_endpoints", pkColumn: "id", encColumn: "secret_enc", nullable: true},
		{name: "webmail_session", pkColumn: "id", encColumn: "imap_password_enc", nullable: false},
		{name: "webmail_user_smime_cert", pkColumn: "id", encColumn: "key_material_ciphertext", nullable: false},
		{name: "webmail_scheduled_send", pkColumn: "id", encColumn: "mime_body_ciphertext", nullable: false},
		{name: "webmail_scheduled_send", pkColumn: "id", encColumn: "rcpt_envelope_ciphertext", nullable: false},
		{name: "db_clusters", pkColumn: "id", encColumn: "credentials_enc", nullable: true},
		{name: "cpanel_migrations", pkColumn: "id", encColumn: "source_token_enc", nullable: true},
		{name: "cpanel_migrations", pkColumn: "id", encColumn: "credentials_enc", nullable: true},
		{name: "users", pkColumn: "id", encColumn: "totp_secret_enc", nullable: true},
		// Keyed by the unique id: the primary key spans two columns.
		{name: "dns_cluster_tsig_keys", pkColumn: "id", encColumn: "secret_enc", nullable: false},
		{name: "dns_cluster_node_state", pkColumn: "node_id", encColumn: "desired_request_enc", nullable: true},
		{name: "dns_cluster_node_state", pkColumn: "node_id", encColumn: "applied_request_enc", nullable: true},
	}
}

// RotationStats reports row counts per table after a rotation pass.
// Operators expect a tally so they can sanity-check the result
// against their own knowledge of how many providers / channels /
// app connections the panel holds.
type RotationStats struct {
	Table     string
	Rotated   int
	Unchanged int // rows where decrypt-with-new succeeded already (idempotent re-run)
}

// RotateEncryptionKey re-encrypts every protected column in the
// schema from `oldKey` to `newKey`. Both keys must be 32-byte
// hex-encoded AES-256 keys (same shape as Encrypt/Decrypt). The
// whole pass runs inside a single serializable transaction; either
// every row flips to the new key or nothing does.
//
// SAFETY:
//
//	The panel binary MUST NOT be writing to the database while
//	this runs. The rotation tool does not signal the panel; the
//	operator is expected to stop it first. If the panel is up,
//	any row created after our SELECT but before our COMMIT will
//	be encrypted with the *old* key and ignored by this pass —
//	the next admin to read it through the (now-rotated) panel
//	will hit a decrypt error and the row will look corrupted.
//
// Idempotency:
//
//	Running this twice in a row with the same (old, new) keys
//	is safe-ish — the second pass will fail to decrypt with
//	`oldKey` for every row (because they were already rotated)
//	and abort with an error. Running with (new, new) is a
//	no-op. The tool prefers loud failures over silent partial
//	state.
func RotateEncryptionKey(ctx context.Context, db *sql.DB, oldKey, newKey string) ([]RotationStats, error) {
	if oldKey == newKey {
		return nil, errors.New("old and new keys are identical — refusing to rotate to the same key")
	}
	if err := validateKey(oldKey); err != nil {
		return nil, fmt.Errorf("old key: %w", err)
	}
	if err := validateKey(newKey); err != nil {
		return nil, fmt.Errorf("new key: %w", err)
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var stats []RotationStats
	for _, t := range RotationPlan() {
		s, err := rotateTable(ctx, tx, t, oldKey, newKey)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.name, err)
		}
		stats = append(stats, s)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return stats, nil
}

// rotateTable streams every encrypted row in the table, decrypts
// with the old key, re-encrypts with the new key, and writes back.
// `FOR UPDATE` blocks any concurrent writer that bypasses the
// "panel-down" rule — the rotation will error rather than race.
func rotateTable(ctx context.Context, tx *sql.Tx, t rotationTable, oldKey, newKey string) (RotationStats, error) {
	stats := RotationStats{Table: t.name}

	// #nosec G201 -- table/column names come from the internal
	// rotationTable registry below, never from user input. Postgres
	// won't accept identifier placeholders, so format-string is the
	// only option for parameterising over a fixed set of tables.
	q := fmt.Sprintf(
		`SELECT %s, %s FROM %s WHERE %s IS NOT NULL FOR UPDATE`,
		t.pkColumn, t.encColumn, t.name, t.encColumn,
	)
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return stats, fmt.Errorf("select: %w", err)
	}
	type row struct {
		id  any
		enc []byte
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.enc); err != nil {
			_ = rows.Close()
			return stats, fmt.Errorf("scan: %w", err)
		}
		batch = append(batch, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return stats, fmt.Errorf("rows: %w", err)
	}
	_ = rows.Close()

	upd := fmt.Sprintf(`UPDATE %s SET %s = $1 WHERE %s = $2`, t.name, t.encColumn, t.pkColumn) // #nosec G201 -- see rationale on the SELECT above
	for _, r := range batch {
		plain, err := Decrypt(r.enc, oldKey)
		if err != nil {
			return stats, fmt.Errorf("decrypt %s/%v with old key: %w", t.name, r.id, err)
		}
		fresh, err := Encrypt(plain, newKey)
		if err != nil {
			return stats, fmt.Errorf("encrypt %s/%v with new key: %w", t.name, r.id, err)
		}
		if _, err := tx.ExecContext(ctx, upd, fresh, r.id); err != nil {
			return stats, fmt.Errorf("update %s/%v: %w", t.name, r.id, err)
		}
		stats.Rotated++
	}
	return stats, nil
}

// validateKey fails fast on a malformed hex key so the rotation
// tool errors before opening a transaction. Reuses Encrypt's
// existing hex-decode + length check rather than duplicating it.
func validateKey(hexKey string) error {
	_, err := Encrypt([]byte{0}, hexKey)
	return err
}
