package openpgp

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

var softDeleteLineRE = regexp.MustCompile(`(?m)^\s*DELETE\s+FROM\s+([a-z_]+)\s+WHERE\s+([a-z_]+)\s*=\s*NEW\.id;`)

func TestMigration000107OpenPGPKeySchemaContract(t *testing.T) {
	migrations := migrationsDir(t)
	up := migrationText(t, filepath.Join(migrations, "000107_webmail_user_openpgp_key.up.sql"))
	table := migrationTable(t, up, "webmail_user_openpgp_key")

	for _, want := range []string{
		"id                  UUID        PRIMARY KEY",
		"email_account_id    UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"key_id              TEXT        NOT NULL",
		"fingerprint_hex     TEXT        NOT NULL",
		"pubkey_armored      TEXT        NOT NULL",
		"privkey_ciphertext  BYTEA       NOT NULL",
		"privkey_nonce       BYTEA       NOT NULL",
		"kdf_name            TEXT        NOT NULL",
		"kdf_params          JSONB       NOT NULL",
		"created_at          TIMESTAMPTZ NOT NULL DEFAULT now()",
		"revoked_at          TIMESTAMPTZ",
		"CHECK (kdf_name = 'argon2id')",
		"CHECK (fingerprint_hex ~ '^[0-9a-f]{40,64}$')",
		"CHECK (key_id ~ '^[0-9A-Fa-f]{8,16}$')",
		"CHECK (octet_length(privkey_nonce) = 12)",
		"CHECK (octet_length(pubkey_armored) BETWEEN 64 AND 65536)",
		"CHECK (octet_length(privkey_ciphertext) BETWEEN 64 AND 524288)",
		"(kdf_params ? 'salt_b64url')",
		"(kdf_params ? 'memory_kib')",
		"(kdf_params ? 'iterations')",
		"(kdf_params ? 'parallelism')",
		"(kdf_params ? 'version')",
		"(kdf_params - 'salt_b64url' - 'memory_kib' - 'iterations' - 'parallelism' - 'version') = '{}'::jsonb",
		"(kdf_params ->> 'salt_b64url') ~ '^[A-Za-z0-9_-]{22,256}={0,2}$'",
		"octet_length(kdf_params ->> 'salt_b64url') BETWEEN 22 AND 258",
		"(kdf_params ->> 'memory_kib') ~ '^[0-9]{1,7}$'",
		"(kdf_params ->> 'iterations') ~ '^[0-9]{1,2}$'",
		"(kdf_params ->> 'parallelism') ~ '^[0-9]$'",
		"(kdf_params ->> 'version') ~ '^[0-9]{1,2}$'",
		"(kdf_params ->> 'memory_kib')::int BETWEEN 65536 AND 1048576",
		"(kdf_params ->> 'iterations')::int BETWEEN 3 AND 16",
		"(kdf_params ->> 'parallelism')::int BETWEEN 1 AND 8",
		"(kdf_params ->> 'version')::int = 19",
	} {
		if !strings.Contains(table, want) {
			t.Fatalf("000107 OpenPGP key table missing %s", want)
		}
	}
	for _, want := range []string{
		"CREATE UNIQUE INDEX webmail_user_openpgp_key_account_fingerprint_idx",
		"ON webmail_user_openpgp_key (email_account_id, fingerprint_hex);",
	} {
		if !strings.Contains(up, want) {
			t.Fatalf("000107 up missing %s", want)
		}
	}
	for _, forbidden := range []string{"plaintext", "private_key_pem", "passphrase"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("000107 OpenPGP key table must not store %s", forbidden)
		}
	}
}

func TestMigration000108OpenPGPPubkeyRingSchemaContract(t *testing.T) {
	migrations := migrationsDir(t)
	up := migrationText(t, filepath.Join(migrations, "000108_webmail_user_openpgp_pubkey_ring.up.sql"))
	table := migrationTable(t, up, "webmail_user_openpgp_pubkey_ring")

	for _, want := range []string{
		"id                     UUID        PRIMARY KEY",
		"email_account_id       UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"recipient_email_lower  TEXT        NOT NULL",
		"fingerprint_hex        TEXT        NOT NULL",
		"key_id                 TEXT        NOT NULL",
		"pubkey_armored         TEXT        NOT NULL",
		"trust_state            TEXT        NOT NULL",
		"created_at             TIMESTAMPTZ NOT NULL DEFAULT now()",
		"revoked_at             TIMESTAMPTZ",
		"'trusted'",
		"'untrusted'",
		"'revoked'",
		"CHECK (octet_length(recipient_email_lower) BETWEEN 3 AND 320)",
		"CHECK (recipient_email_lower = lower(recipient_email_lower))",
		"CHECK (fingerprint_hex ~ '^[0-9a-f]{40,64}$')",
		"CHECK (key_id ~ '^[0-9A-Fa-f]{8,16}$')",
		"CHECK (octet_length(pubkey_armored) BETWEEN 64 AND 65536)",
	} {
		if !strings.Contains(table, want) {
			t.Fatalf("000108 OpenPGP pubkey ring table missing %s", want)
		}
	}
	for _, want := range []string{
		"CREATE UNIQUE INDEX webmail_user_openpgp_pubkey_ring_account_recipient_fp_idx",
		"ON webmail_user_openpgp_pubkey_ring (email_account_id, recipient_email_lower, fingerprint_hex);",
		"CREATE INDEX webmail_user_openpgp_pubkey_ring_recipient_idx",
		"ON webmail_user_openpgp_pubkey_ring (email_account_id, recipient_email_lower);",
	} {
		if !strings.Contains(up, want) {
			t.Fatalf("000108 up missing %s", want)
		}
	}
}

func TestMigration000107And000108SoftDeleteTriggerChain(t *testing.T) {
	migrations := migrationsDir(t)
	signatureUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000106_webmail_signature_record.up.sql"))
	openpgpKeyUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000107_webmail_user_openpgp_key.up.sql"))
	openpgpKeyDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000107_webmail_user_openpgp_key.down.sql"))
	pubkeyRingUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000108_webmail_user_openpgp_pubkey_ring.up.sql"))
	pubkeyRingDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000108_webmail_user_openpgp_pubkey_ring.down.sql"))

	assertContainsTargets(t, openpgpKeyUp, signatureUp)
	assertContainsTargets(t, openpgpKeyUp, []string{"webmail_user_openpgp_key:email_account_id"})
	assertSameTargets(t, openpgpKeyDown, signatureUp)

	assertContainsTargets(t, pubkeyRingUp, openpgpKeyUp)
	assertContainsTargets(t, pubkeyRingUp, []string{"webmail_user_openpgp_pubkey_ring:email_account_id"})
	assertSameTargets(t, pubkeyRingDown, openpgpKeyUp)
}

func migrationsDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve current source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", "core", "migrations"))
}

func migrationText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return string(raw)
}

func migrationTable(t *testing.T, text, table string) string {
	t.Helper()
	marker := "CREATE TABLE " + table + " ("
	start := strings.Index(text, marker)
	if start == -1 {
		t.Fatalf("table %s not found", table)
	}
	rest := text[start:]
	end := strings.Index(rest, "\n);")
	if end == -1 {
		t.Fatalf("table %s terminator not found", table)
	}
	return rest[:end+len("\n);")]
}

func migrationSoftDeleteTargets(t *testing.T, path string) []string {
	t.Helper()
	matches := softDeleteLineRE.FindAllStringSubmatch(migrationText(t, path), -1)
	if len(matches) == 0 {
		t.Fatalf("no soft-delete cleanup DELETE lines found in %s", filepath.Base(path))
	}
	targets := make([]string, 0, len(matches))
	for _, match := range matches {
		targets = append(targets, match[1]+":"+match[2])
	}
	sort.Strings(targets)
	return targets
}

func assertContainsTargets(t *testing.T, got, want []string) {
	t.Helper()
	gotSet := make(map[string]struct{}, len(got))
	for _, target := range got {
		gotSet[target] = struct{}{}
	}
	for _, target := range want {
		if _, ok := gotSet[target]; !ok {
			t.Fatalf("soft-delete cleanup targets %s, missing %s", strings.Join(got, ", "), target)
		}
	}
}

func assertSameTargets(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("soft-delete cleanup targets got [%s], want [%s]", strings.Join(got, ", "), strings.Join(want, ", "))
	}
}
