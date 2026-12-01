package stage7e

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

func TestMigration000109TemplateSchemaContract(t *testing.T) {
	migrations := migrationsDir(t)
	up := migrationText(t, filepath.Join(migrations, "000109_webmail_template.up.sql"))
	down := migrationText(t, filepath.Join(migrations, "000109_webmail_template.down.sql"))
	table := migrationTable(t, up, "webmail_template")

	for _, want := range []string{
		"CREATE OR REPLACE FUNCTION webmail_template_valid_attachment_hashes(hashes JSONB)",
		"FROM jsonb_array_elements_text(hashes) AS elem(hash)",
		"id                  UUID        PRIMARY KEY",
		"email_account_id    UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"name                TEXT        NOT NULL",
		"subject             TEXT        NOT NULL",
		"body_text           TEXT        NOT NULL",
		"body_html           TEXT",
		"attachment_hashes   JSONB       NOT NULL DEFAULT '[]'::jsonb",
		"created_at          TIMESTAMPTZ NOT NULL DEFAULT now()",
		"updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()",
		"CHECK (octet_length(name) BETWEEN 1 AND 128)",
		"CHECK (octet_length(subject) <= 998)",
		"CHECK (octet_length(body_text) <= 1048576)",
		"CHECK (body_html IS NULL OR octet_length(body_html) <= 1048576)",
		"CHECK (webmail_template_valid_attachment_hashes(attachment_hashes))",
		"ALTER TABLE webmail_draft_index\n    ADD COLUMN source_template_id UUID;",
		"CREATE INDEX webmail_template_account_name_idx",
		"ON webmail_template (email_account_id, lower(name));",
	} {
		if !strings.Contains(up, want) && !strings.Contains(table, want) {
			t.Fatalf("000109 template migration missing %s", want)
		}
	}
	if strings.Contains(table, "SELECT 1") || strings.Contains(table, "NOT EXISTS") {
		t.Fatalf("000109 template CHECK constraint must not use a subquery:\n%s", table)
	}
	for _, want := range []string{
		"DROP TABLE IF EXISTS webmail_template;",
		"DROP FUNCTION IF EXISTS webmail_template_valid_attachment_hashes(JSONB);",
		"ALTER TABLE webmail_draft_index DROP COLUMN IF EXISTS source_template_id;",
	} {
		if !strings.Contains(down, want) {
			t.Fatalf("000109 down missing %s", want)
		}
	}
}

func TestMigration000110ScheduledSendSchemaContract(t *testing.T) {
	up := migrationText(t, filepath.Join(migrationsDir(t), "000110_webmail_scheduled_send.up.sql"))
	table := migrationTable(t, up, "webmail_scheduled_send")

	for _, want := range []string{
		"id                       UUID        PRIMARY KEY",
		"email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"identity_id              UUID",
		"idempotency_key          TEXT        NOT NULL",
		"mime_body_ciphertext     BYTEA       NOT NULL",
		"rcpt_envelope_ciphertext BYTEA       NOT NULL",
		"crypto_options           JSONB       NOT NULL DEFAULT '{}'::jsonb",
		"send_after_at            TIMESTAMPTZ NOT NULL",
		"status                   TEXT        NOT NULL",
		"locked_at                TIMESTAMPTZ",
		"dispatched_at            TIMESTAMPTZ",
		"last_attempt_at          TIMESTAMPTZ",
		"attempts                 INTEGER     NOT NULL DEFAULT 0",
		"last_error_code          TEXT",
		"created_at               TIMESTAMPTZ NOT NULL DEFAULT now()",
		"'scheduled'",
		"'dispatching'",
		"'dispatched'",
		"'cancelled'",
		"'delivery_error'",
		"CHECK (attempts >= 0)",
		"CHECK (octet_length(idempotency_key) BETWEEN 1 AND 128)",
		"CHECK (jsonb_typeof(crypto_options) = 'object')",
		"FOREIGN KEY (identity_id, email_account_id)\n        REFERENCES webmail_identity (id, email_account_id)\n        ON DELETE SET NULL (identity_id)",
		"CREATE UNIQUE INDEX webmail_scheduled_send_idempotency_idx",
		"ON webmail_scheduled_send (email_account_id, idempotency_key);",
		"CREATE INDEX webmail_scheduled_send_due_idx",
		"ON webmail_scheduled_send (send_after_at)\n    WHERE status = 'scheduled';",
	} {
		if !strings.Contains(up, want) && !strings.Contains(table, want) {
			t.Fatalf("000110 scheduled-send migration missing %s", want)
		}
	}
	for _, forbidden := range []string{"mime_body_plain", "rcpt_envelope_plain", "plaintext"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("000110 scheduled-send table must not store %s", forbidden)
		}
	}
}

func TestMigration000111ReceiptSchemaContract(t *testing.T) {
	up := migrationText(t, filepath.Join(migrationsDir(t), "000111_webmail_receipts.up.sql"))
	requestTable := migrationTable(t, up, "webmail_receipt_request")
	receiptTable := migrationTable(t, up, "webmail_message_receipt")

	for _, want := range []string{
		"id                       UUID        PRIMARY KEY",
		"email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"identity_id              UUID",
		"originating_message_id   TEXT        NOT NULL",
		"requested_to             JSONB       NOT NULL DEFAULT '[]'::jsonb",
		"sent_at                  TIMESTAMPTZ NOT NULL",
		"created_at               TIMESTAMPTZ NOT NULL DEFAULT now()",
		"FOREIGN KEY (identity_id, email_account_id)\n        REFERENCES webmail_identity (id, email_account_id)\n        ON DELETE SET NULL (identity_id)",
		"CHECK (octet_length(originating_message_id) BETWEEN 3 AND 998)",
		"CHECK (jsonb_typeof(requested_to) = 'array')",
		"CREATE UNIQUE INDEX webmail_receipt_request_origmsg_idx",
		"ON webmail_receipt_request (email_account_id, originating_message_id);",
	} {
		if !strings.Contains(up, want) && !strings.Contains(requestTable, want) {
			t.Fatalf("000111 receipt request migration missing %s", want)
		}
	}
	for _, want := range []string{
		"id                      UUID        PRIMARY KEY",
		"email_account_id        UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE",
		"originating_message_id  TEXT        NOT NULL",
		"reporting_message_id    TEXT",
		"reporting_from          TEXT        NOT NULL",
		"final_recipient         TEXT",
		"receipt_status          TEXT        NOT NULL",
		"matched                 BOOLEAN     NOT NULL DEFAULT false",
		"received_at             TIMESTAMPTZ NOT NULL DEFAULT now()",
		"'displayed'",
		"'deleted'",
		"'dispatched'",
		"'processed'",
		"'failed'",
		"'denied'",
		"'unknown'",
		"CREATE UNIQUE INDEX webmail_message_receipt_reporting_idx",
		"ON webmail_message_receipt (email_account_id, reporting_message_id)\n    WHERE reporting_message_id IS NOT NULL;",
		"CREATE INDEX webmail_message_receipt_originating_idx",
		"ON webmail_message_receipt (email_account_id, originating_message_id);",
	} {
		if !strings.Contains(up, want) && !strings.Contains(receiptTable, want) {
			t.Fatalf("000111 message receipt migration missing %s", want)
		}
	}
}

func TestMigration000109Through000111SoftDeleteTriggerChain(t *testing.T) {
	migrations := migrationsDir(t)
	openpgpRingUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000108_webmail_user_openpgp_pubkey_ring.up.sql"))
	templateUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000109_webmail_template.up.sql"))
	templateDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000109_webmail_template.down.sql"))
	scheduledUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000110_webmail_scheduled_send.up.sql"))
	scheduledDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000110_webmail_scheduled_send.down.sql"))
	receiptsUp := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000111_webmail_receipts.up.sql"))
	receiptsDown := migrationSoftDeleteTargets(t, filepath.Join(migrations, "000111_webmail_receipts.down.sql"))

	assertContainsTargets(t, templateUp, openpgpRingUp)
	assertContainsTargets(t, templateUp, []string{"webmail_template:email_account_id"})
	assertSameTargets(t, templateDown, openpgpRingUp)

	assertContainsTargets(t, scheduledUp, templateUp)
	assertContainsTargets(t, scheduledUp, []string{"webmail_scheduled_send:email_account_id"})
	assertSameTargets(t, scheduledDown, templateUp)

	assertContainsTargets(t, receiptsUp, scheduledUp)
	assertContainsTargets(t, receiptsUp, []string{
		"webmail_receipt_request:email_account_id",
		"webmail_message_receipt:email_account_id",
	})
	assertSameTargets(t, receiptsDown, scheduledUp)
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
