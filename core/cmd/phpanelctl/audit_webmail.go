// audit_webmail.go implements `phpanelctl audit-webmail-migration`.
//
// The Phase 7-A migrations drop the legacy panel-Postgres webmail
// tables, guarded by an inlined preflight that refuses to run while any
// non-deleted email account still has legacy rows without a complete
// webmail_migration_ledger entry for all seven kinds. That guard fails
// the deploy if migration is incomplete, which is safe but surfaces late.
// This command runs the same check read-only so an operator can confirm,
// before deploying, that no mailbox will block the drops.
//
// It is read-only: it never writes the ledger, never touches the agent,
// and never drops anything. It exits non-zero when at least one mailbox
// would block the drops, so a deploy script can gate on it.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// auditKinds are the seven migration kinds the 7-A drop preflight
// requires complete for every mailbox that still holds legacy rows.
var auditKinds = []string{"addressbook", "contact", "recipient", "calendar", "event", "upload", "draft"}

// auditLegacyTables are the panel-Postgres legacy tables whose
// email_account_id rows gate the 7-A drops. Kept in sync with the
// inlined preflight in core/migrations/000095..000104.
var auditLegacyTables = []string{
	"webmail_addressbook",
	"webmail_contact",
	"webmail_contact_email",
	"webmail_recipient_history",
	"webmail_calendar",
	"webmail_event",
	"webmail_event_instance",
	"webmail_upload",
	"webmail_draft",
}

// errAuditBlockers signals that at least one mailbox would block the
// 7-A table-drop migrations. Returned so the CLI exits non-zero.
var errAuditBlockers = errors.New("audit-webmail-migration: mailboxes block the webmail table drops")

type auditBlocker struct {
	Mailbox        string   `json:"mailbox"`
	AccountID      string   `json:"account_id"`
	EmailAccountID string   `json:"email_account_id"`
	Reasons        []string `json:"reasons"`
}

type auditReport struct {
	LegacyTablesPresent []string       `json:"legacy_tables_present"`
	MailboxesWithLegacy int            `json:"mailboxes_with_legacy_rows"`
	Ready               int            `json:"mailboxes_ready"`
	Blockers            []auditBlocker `json:"blockers"`
}

func runAuditWebmailMigration(args []string) error {
	return runAuditWebmailMigrationWithIO(args, os.Stdout, os.Stderr, openMigratorDB)
}

func runAuditWebmailMigrationWithIO(args []string, stdout, stderr io.Writer, openDB dbOpener) error {
	fs := flag.NewFlagSet("audit-webmail-migration", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/phpanel/core.yaml", "panel config path")
	asJSON := fs.Bool("json", false, "emit the report as JSON")
	if err := fs.Parse(args); err != nil {
		return migrateValidationCause("parse flags", err)
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "audit-webmail-migration: unexpected positional arguments")
		return migrateValidationError("positional arguments")
	}

	database, closeDB, err := openDB(strings.TrimSpace(*configPath))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "audit-webmail-migration: open database: %v\n", err)
		return migrateRuntimeError("open db", err)
	}
	if closeDB == nil {
		closeDB = func() error { return nil }
	}

	report, runErr := auditWebmailMigration(context.Background(), database)
	if cErr := closeDB(); cErr != nil && runErr == nil {
		runErr = migrateRuntimeError("close db", cErr)
	}
	if runErr != nil {
		_, _ = fmt.Fprintf(stderr, "audit-webmail-migration: %v\n", runErr)
		return runErr
	}

	if err := writeAuditReport(stdout, report, *asJSON); err != nil {
		return migrateRuntimeError("write report", err)
	}
	if len(report.Blockers) > 0 {
		return errAuditBlockers
	}
	return nil
}

func auditWebmailMigration(ctx context.Context, database migrateDB) (auditReport, error) {
	present, err := presentLegacyTables(ctx, database)
	if err != nil {
		return auditReport{}, err
	}
	report := auditReport{LegacyTablesPresent: present}
	if len(present) == 0 {
		return report, nil
	}

	total, err := countMailboxesWithLegacy(ctx, database, present)
	if err != nil {
		return auditReport{}, err
	}
	report.MailboxesWithLegacy = total

	blockers, err := selectAuditBlockers(ctx, database, present)
	if err != nil {
		return auditReport{}, err
	}
	report.Blockers = blockers
	report.Ready = total - len(blockers)
	if report.Ready < 0 {
		report.Ready = 0
	}
	return report, nil
}

func presentLegacyTables(ctx context.Context, database migrateDB) ([]string, error) {
	present := make([]string, 0, len(auditLegacyTables))
	for _, table := range auditLegacyTables {
		var reg sql.NullString
		if err := database.QueryRowContext(ctx, "SELECT to_regclass($1)", table).Scan(&reg); err != nil {
			return nil, fmt.Errorf("probe table %s: %w", table, err)
		}
		if reg.Valid && reg.String != "" {
			present = append(present, table)
		}
	}
	return present, nil
}

func legacyUnionCTE(present []string) string {
	parts := make([]string, 0, len(present))
	for _, table := range present {
		// table is a member of the fixed auditLegacyTables allowlist,
		// never user input, so direct interpolation is safe.
		parts = append(parts, fmt.Sprintf("SELECT DISTINCT email_account_id FROM %s", table))
	}
	return strings.Join(parts, "\n      UNION\n      ")
}

func countMailboxesWithLegacy(ctx context.Context, database migrateDB, present []string) (int, error) {
	// #nosec G201 -- legacyUnionCTE interpolates only fixed allowlist table names.
	query := fmt.Sprintf(`
WITH legacy(email_account_id) AS (
      %s
)
SELECT count(DISTINCT ea.id)
  FROM email_accounts ea
  JOIN accounts a ON a.id = ea.account_id
  JOIN legacy l ON l.email_account_id = ea.id
 WHERE ea.status <> 'deleted'
   AND a.status  <> 'deleted'`, legacyUnionCTE(present))

	var total int64
	if err := database.QueryRowContext(ctx, query).Scan(&total); err != nil {
		return 0, fmt.Errorf("count mailboxes with legacy rows: %w", err)
	}
	return int(total), nil
}

func selectAuditBlockers(ctx context.Context, database migrateDB, present []string) ([]auditBlocker, error) {
	kindsValues := make([]string, 0, len(auditKinds))
	for _, kind := range auditKinds {
		kindsValues = append(kindsValues, "('"+kind+"')")
	}
	// #nosec G201 -- legacyUnionCTE and kindsValues interpolate only fixed allowlist constants.
	query := fmt.Sprintf(`
WITH legacy(email_account_id) AS (
      %s
),
kinds(kind) AS (VALUES %s)
SELECT ea.id::text,
       a.id::text,
       COALESCE(lower(ea.local_part) || '@' || lower(d.name), ea.id::text) AS mailbox,
       (a.node_id IS NULL) AS no_node,
       k.kind,
       COALESCE(wml.status, '<missing>') AS status,
       COALESCE(wml.completed_at::text, '<missing>') AS completed_at
  FROM email_accounts ea
  JOIN accounts a ON a.id = ea.account_id
  JOIN legacy   l ON l.email_account_id = ea.id
  LEFT JOIN domains d ON d.id = ea.domain_id
  CROSS JOIN kinds k
  LEFT JOIN webmail_migration_ledger wml
    ON wml.email_account_id = ea.id AND wml.kind = k.kind
 WHERE ea.status <> 'deleted'
   AND a.status  <> 'deleted'
   AND (a.node_id IS NULL OR wml.status IS DISTINCT FROM 'complete' OR wml.completed_at IS NULL)
 ORDER BY mailbox, k.kind`, legacyUnionCTE(present), strings.Join(kindsValues, ", "))

	rows, err := database.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("select audit blockers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	byMailbox := map[string]*auditBlocker{}
	order := make([]string, 0)
	for rows.Next() {
		var id, accountID, mailbox, kind, status, completedAt string
		var noNode bool
		if err := rows.Scan(&id, &accountID, &mailbox, &noNode, &kind, &status, &completedAt); err != nil {
			return nil, fmt.Errorf("scan audit blocker: %w", err)
		}
		b, ok := byMailbox[id]
		if !ok {
			b = &auditBlocker{Mailbox: mailbox, AccountID: accountID, EmailAccountID: id}
			byMailbox[id] = b
			order = append(order, id)
		}
		if noNode {
			if !hasReason(b.Reasons, "account has no node_id") {
				b.Reasons = append(b.Reasons, "account has no node_id")
			}
			continue
		}
		b.Reasons = append(b.Reasons, fmt.Sprintf("kind %s not migrated (ledger status %s, completed_at %s)", kind, status, completedAt))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit blockers: %w", err)
	}

	out := make([]auditBlocker, 0, len(order))
	for _, id := range order {
		out = append(out, *byMailbox[id])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mailbox < out[j].Mailbox })
	return out, nil
}

func hasReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}

func writeAuditReport(w io.Writer, report auditReport, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	if len(report.LegacyTablesPresent) == 0 {
		_, err := fmt.Fprintln(w, "audit-webmail-migration: no legacy webmail tables present; the 7-A drops are satisfied")
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "audit-webmail-migration\n")
	fmt.Fprintf(&b, "  legacy tables present : %s\n", strings.Join(report.LegacyTablesPresent, ", "))
	fmt.Fprintf(&b, "  mailboxes with legacy : %d\n", report.MailboxesWithLegacy)
	fmt.Fprintf(&b, "  ready (all complete)  : %d\n", report.Ready)
	fmt.Fprintf(&b, "  blocking the drops    : %d\n", len(report.Blockers))
	for _, blk := range report.Blockers {
		fmt.Fprintf(&b, "  - %s (account_id=%s, email_account_id=%s)\n", blk.Mailbox, blk.AccountID, blk.EmailAccountID)
		for _, reason := range blk.Reasons {
			fmt.Fprintf(&b, "      %s\n", reason)
		}
	}
	if len(report.Blockers) == 0 {
		fmt.Fprintf(&b, "  result: ready; the 7-A table drops will not block\n")
	} else if reportHasNoNodeBlockers(report) {
		fmt.Fprintf(&b, "  result: NOT ready; assign node_id for no-node accounts, then run `phpanelctl migrate-webmail-tenant --tenant <account_id> --email-account <email_account_id> --apply` for ledger blockers before deploying\n")
	} else {
		fmt.Fprintf(&b, "  result: NOT ready; run `phpanelctl migrate-webmail-tenant --tenant <account_id> --email-account <email_account_id> --apply` for the mailboxes above before deploying\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func reportHasNoNodeBlockers(report auditReport) bool {
	for _, blk := range report.Blockers {
		if hasReason(blk.Reasons, "account has no node_id") {
			return true
		}
	}
	return false
}
