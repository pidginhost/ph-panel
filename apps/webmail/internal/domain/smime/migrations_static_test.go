package smime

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

func TestMigration000105SmimeCertSchemaContract(t *testing.T) {
	migrations := migrationsDir(t)
	up := migrationText(t, filepath.Join(migrations, "000105_webmail_user_smime_cert.up.sql"))
	table := migrationTable(t, up, "webmail_user_smime_cert")

	for _, want := range []string{
		"id                       UUID        PRIMARY KEY",
		"email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"identity_id              UUID",
		"key_material_ciphertext  BYTEA       NOT NULL",
		"subject_dn               TEXT        NOT NULL",
		"issuer_dn                TEXT        NOT NULL",
		"not_before               TIMESTAMPTZ NOT NULL",
		"not_after                TIMESTAMPTZ NOT NULL",
		"fingerprint_sha256       BYTEA       NOT NULL",
		"revoked_at               TIMESTAMPTZ",
		"FOREIGN KEY (identity_id, email_account_id)\n        REFERENCES webmail_identity (id, email_account_id)\n        ON DELETE SET NULL (identity_id)",
		"CHECK (not_after > not_before)",
		"CHECK (octet_length(fingerprint_sha256) = 32)",
	} {
		if !strings.Contains(table, want) {
			t.Fatalf("000105 cert table missing %s", want)
		}
	}
	for _, want := range []string{
		"CREATE UNIQUE INDEX webmail_user_smime_cert_account_fingerprint_idx",
		"ON webmail_user_smime_cert (email_account_id, fingerprint_sha256);",
	} {
		if !strings.Contains(up, want) {
			t.Fatalf("000105 up missing %s", want)
		}
	}
	for _, forbidden := range []string{"passphrase", "plaintext", "private_key_pem"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("000105 cert table must not store %s", forbidden)
		}
	}
}

func TestMigration000106SignatureRecordSchemaContract(t *testing.T) {
	migrations := migrationsDir(t)
	up := migrationText(t, filepath.Join(migrations, "000106_webmail_signature_record.up.sql"))
	table := migrationTable(t, up, "webmail_signature_record")

	for _, want := range []string{
		"id                         UUID        PRIMARY KEY",
		"email_account_id           UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"mailbox                    TEXT        NOT NULL",
		"uidvalidity                BIGINT      NOT NULL",
		"uid                        BIGINT      NOT NULL",
		"rfc5322_message_id         TEXT",
		"signer_email               TEXT",
		"signer_subject             TEXT",
		"issuer                     TEXT",
		"signer_fingerprint_sha256  BYTEA",
		"signature_sha256           BYTEA       NOT NULL",
		"reason_code                TEXT        NOT NULL",
		"verified_at                TIMESTAMPTZ NOT NULL DEFAULT now()",
		"'valid'",
		"'invalid'",
		"'unknown_issuer'",
		"'expired'",
		"'revoked'",
		"'unsupported'",
		"CHECK (octet_length(signature_sha256) = 32)",
		"CHECK (signer_fingerprint_sha256 IS NULL OR octet_length(signer_fingerprint_sha256) = 32)",
	} {
		if !strings.Contains(table, want) {
			t.Fatalf("000106 signature table missing %s", want)
		}
	}
	for _, want := range []string{
		"CREATE UNIQUE INDEX webmail_signature_record_message_idx",
		"ON webmail_signature_record (email_account_id, mailbox, uidvalidity, uid, signature_sha256);",
	} {
		if !strings.Contains(up, want) {
			t.Fatalf("000106 up missing %s", want)
		}
	}
	for _, forbidden := range []string{"raw_error", "parser_error", "body_html", "body_text", "raw_mime"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("000106 signature table must not store %s", forbidden)
		}
	}
}

func TestMigration000105And000106SoftDeleteTriggerChain(t *testing.T) {
	migrations := migrationsDir(t)
	postDrop := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000104_webmail_drop_draft.up.sql"))
	certUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000105_webmail_user_smime_cert.up.sql"))
	certDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000105_webmail_user_smime_cert.down.sql"))
	signatureUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000106_webmail_signature_record.up.sql"))
	signatureDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000106_webmail_signature_record.down.sql"))

	assertContainsTargets(t, certUp, postDrop)
	assertContainsTargets(t, certUp, []string{"webmail_user_smime_cert:email_account_id"})
	assertSameTargets(t, certDown, postDrop)

	assertContainsTargets(t, signatureUp, certUp)
	assertContainsTargets(t, signatureUp, []string{"webmail_signature_record:email_account_id"})
	assertSameTargets(t, signatureDown, certUp)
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
