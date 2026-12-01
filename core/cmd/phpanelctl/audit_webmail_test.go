package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// auditScenario configures the fake DB for one audit run: which legacy
// tables to_regclass reports present, the count of mailboxes with
// legacy rows, and the blocker rows the preflight query returns.
type auditScenario struct {
	present     map[string]bool
	total       int
	blockerRows [][]any
}

func (s auditScenario) opener() dbOpener {
	db := fakeMigrateDB{
		rowFunc: func(_ context.Context, query string, args ...any) migrateRow {
			switch {
			case strings.Contains(query, "to_regclass"):
				table, _ := args[0].(string)
				if s.present[table] {
					return fakeMigrateRow{values: []any{table}}
				}
				return fakeMigrateRow{values: []any{nil}}
			case strings.Contains(query, "count(DISTINCT ea.id)"):
				return fakeMigrateRow{values: []any{int64(s.total)}}
			default:
				return fakeMigrateRow{err: fmt.Errorf("unexpected row query: %s", query)}
			}
		},
		queryFunc: func(_ context.Context, query string, _ ...any) (migrateRows, error) {
			if strings.Contains(query, "kinds(kind) AS (VALUES") {
				return &fakeMigrateRows{rows: s.blockerRows}, nil
			}
			return nil, fmt.Errorf("unexpected query: %s", query)
		},
	}
	return func(string) (migrateDB, func() error, error) {
		return db, func() error { return nil }, nil
	}
}

func TestAuditWebmailMigrationNoLegacyTables(t *testing.T) {
	var out, errOut bytes.Buffer
	sc := auditScenario{present: map[string]bool{}}
	err := runAuditWebmailMigrationWithIO(nil, &out, &errOut, sc.opener())
	if err != nil {
		t.Fatalf("expected nil error, got %v (stderr=%s)", err, errOut.String())
	}
	if !strings.Contains(out.String(), "no legacy webmail tables present") {
		t.Fatalf("expected drops-satisfied message, got: %s", out.String())
	}
}

func TestAuditWebmailMigrationReadyNoBlockers(t *testing.T) {
	var out, errOut bytes.Buffer
	sc := auditScenario{
		present:     map[string]bool{"webmail_contact": true},
		total:       3,
		blockerRows: nil,
	}
	err := runAuditWebmailMigrationWithIO(nil, &out, &errOut, sc.opener())
	if err != nil {
		t.Fatalf("expected nil error, got %v (stderr=%s)", err, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "ready (all complete)  : 3") {
		t.Fatalf("expected ready count 3, got: %s", got)
	}
	if !strings.Contains(got, "result: ready") {
		t.Fatalf("expected ready result, got: %s", got)
	}
}

func TestAuditWebmailMigrationReportsBlockers(t *testing.T) {
	var out, errOut bytes.Buffer
	sc := auditScenario{
		present: map[string]bool{"webmail_contact": true},
		total:   2,
		blockerRows: [][]any{
			{"11111111-1111-1111-1111-111111111111", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "a@x.test", true, "addressbook", "<missing>", "<missing>"},
			{"22222222-2222-2222-2222-222222222222", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "b@x.test", false, "calendar", "running", "<missing>"},
		},
	}
	err := runAuditWebmailMigrationWithIO(nil, &out, &errOut, sc.opener())
	if !errors.Is(err, errAuditBlockers) {
		t.Fatalf("expected errAuditBlockers, got %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "blocking the drops    : 2") {
		t.Fatalf("expected 2 blockers, got: %s", got)
	}
	if !strings.Contains(got, "a@x.test (account_id=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa, email_account_id=11111111-1111-1111-1111-111111111111)") ||
		!strings.Contains(got, "account has no node_id") {
		t.Fatalf("expected no-node-id reason for a@x.test, got: %s", got)
	}
	if !strings.Contains(got, "b@x.test") ||
		!strings.Contains(got, "kind calendar not migrated (ledger status running, completed_at <missing>)") {
		t.Fatalf("expected kind-not-migrated reason for b@x.test, got: %s", got)
	}
	if !strings.Contains(got, "NOT ready") {
		t.Fatalf("expected NOT ready result, got: %s", got)
	}
	if !strings.Contains(got, "assign node_id for no-node accounts") {
		t.Fatalf("expected no-node remediation guidance, got: %s", got)
	}
}

func TestAuditWebmailMigrationDeduplicatesNoNodeReason(t *testing.T) {
	var out, errOut bytes.Buffer
	// A no-node mailbox matches every kind, so the preflight query emits
	// one row per kind. The reason must be reported once, not seven times.
	rows := make([][]any, 0, len(auditKinds))
	for _, kind := range auditKinds {
		rows = append(rows, []any{
			"33333333-3333-3333-3333-333333333333",
			"cccccccc-cccc-cccc-cccc-cccccccccccc",
			"c@x.test",
			true,
			kind,
			"<missing>",
			"<missing>",
		})
	}
	sc := auditScenario{present: map[string]bool{"webmail_draft": true}, total: 1, blockerRows: rows}
	err := runAuditWebmailMigrationWithIO(nil, &out, &errOut, sc.opener())
	if !errors.Is(err, errAuditBlockers) {
		t.Fatalf("expected errAuditBlockers, got %v", err)
	}
	if n := strings.Count(out.String(), "account has no node_id"); n != 1 {
		t.Fatalf("expected the no-node reason once, got %d:\n%s", n, out.String())
	}
}

func TestAuditWebmailMigrationLedgerOnlyGuidance(t *testing.T) {
	var out, errOut bytes.Buffer
	sc := auditScenario{
		present: map[string]bool{"webmail_event": true},
		total:   1,
		blockerRows: [][]any{
			{"44444444-4444-4444-4444-444444444444", "dddddddd-dddd-dddd-dddd-dddddddddddd", "d@x.test", false, "event", "failed", "<missing>"},
		},
	}
	err := runAuditWebmailMigrationWithIO(nil, &out, &errOut, sc.opener())
	if !errors.Is(err, errAuditBlockers) {
		t.Fatalf("expected errAuditBlockers, got %v", err)
	}
	got := out.String()
	if strings.Contains(got, "assign node_id") {
		t.Fatalf("ledger-only blockers should not print no-node guidance: %s", got)
	}
	if !strings.Contains(got, "phpanelctl migrate-webmail-tenant --tenant <account_id> --email-account <email_account_id> --apply") {
		t.Fatalf("expected migrator command guidance, got: %s", got)
	}
}

func TestAuditWebmailMigrationJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	sc := auditScenario{
		present: map[string]bool{"webmail_contact": true},
		total:   1,
		blockerRows: [][]any{
			{"44444444-4444-4444-4444-444444444444", "dddddddd-dddd-dddd-dddd-dddddddddddd", "d@x.test", false, "event", "complete", "<missing>"},
		},
	}
	err := runAuditWebmailMigrationWithIO([]string{"--json"}, &out, &errOut, sc.opener())
	if !errors.Is(err, errAuditBlockers) {
		t.Fatalf("expected errAuditBlockers, got %v", err)
	}
	var report auditReport
	if jErr := json.Unmarshal(out.Bytes(), &report); jErr != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", jErr, out.String())
	}
	if len(report.Blockers) != 1 || report.Blockers[0].Mailbox != "d@x.test" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if report.Blockers[0].AccountID != "dddddddd-dddd-dddd-dddd-dddddddddddd" {
		t.Fatalf("blocker account id = %q", report.Blockers[0].AccountID)
	}
	if len(report.Blockers[0].Reasons) != 1 ||
		report.Blockers[0].Reasons[0] != "kind event not migrated (ledger status complete, completed_at <missing>)" {
		t.Fatalf("unexpected JSON blocker reasons: %+v", report.Blockers[0].Reasons)
	}
}

func TestAuditAllowlistsMatchDropPreflight(t *testing.T) {
	preflight, err := os.ReadFile("../../migrations/webmail_drop_preflight.sql")
	if err != nil {
		t.Fatalf("read preflight: %v", err)
	}
	if want := sqlTextArray(t, string(preflight), "expected_kinds"); !reflect.DeepEqual(auditKinds, want) {
		t.Fatalf("auditKinds drifted from preflight:\ngot  %#v\nwant %#v", auditKinds, want)
	}
	if want := sqlTextArray(t, string(preflight), "legacy_tables"); !reflect.DeepEqual(auditLegacyTables, want) {
		t.Fatalf("auditLegacyTables drifted from preflight:\ngot  %#v\nwant %#v", auditLegacyTables, want)
	}
}

func TestSelectAuditBlockersKeepsDomainJoinPresentationOnly(t *testing.T) {
	var capturedQuery string
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, query string, _ ...any) (migrateRows, error) {
			capturedQuery = query
			return &fakeMigrateRows{}, nil
		},
	}
	if _, err := selectAuditBlockers(context.Background(), db, []string{"webmail_contact"}); err != nil {
		t.Fatalf("select blockers: %v", err)
	}
	if strings.Contains(capturedQuery, "\n  JOIN domains") {
		t.Fatalf("audit blocker query must not filter the preflight blocker set with an inner domains join:\n%s", capturedQuery)
	}
	if !strings.Contains(capturedQuery, "\n  LEFT JOIN domains d ON d.id = ea.domain_id") {
		t.Fatalf("audit blocker query should use domains only for mailbox labels:\n%s", capturedQuery)
	}
	if strings.Contains(capturedQuery, "d.account_id = a.id") {
		t.Fatalf("audit blocker query must not add domain/account predicates absent from the preflight:\n%s", capturedQuery)
	}
	for _, want := range []string{
		"ea.status <> 'deleted'",
		"a.status  <> 'deleted'",
		"(a.node_id IS NULL OR wml.status IS DISTINCT FROM 'complete' OR wml.completed_at IS NULL)",
		"COALESCE(wml.completed_at::text, '<missing>') AS completed_at",
	} {
		if !strings.Contains(capturedQuery, want) {
			t.Fatalf("audit blocker query missing preflight condition %q:\n%s", want, capturedQuery)
		}
	}
}

func sqlTextArray(t *testing.T, sqlText, name string) []string {
	t.Helper()
	needle := name + " CONSTANT text[] := ARRAY["
	start := strings.Index(sqlText, needle)
	if start < 0 {
		t.Fatalf("array %s not found in preflight", name)
	}
	rest := sqlText[start+len(needle):]
	end := strings.Index(rest, "];")
	if end < 0 {
		t.Fatalf("array %s has no closing ];", name)
	}

	var out []string
	for _, line := range strings.Split(rest[:end], "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ","))
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "'") || !strings.HasSuffix(line, "'") {
			t.Fatalf("unexpected %s array entry %q", name, line)
		}
		out = append(out, strings.Trim(line, "'"))
	}
	return out
}
