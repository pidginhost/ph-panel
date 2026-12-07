// migrate_webmail.go implements `phpanelctl migrate-webmail-tenant`.
//
// The subcommand walks the seven legacy webmail kinds (addressbook,
// contact, recipient, calendar, event, upload, draft) per email account
// and migrates each kind's panel-Postgres rows to the tenant's node
// agent via AgentWebmailImportService, recording progress in the
// webmail_migration_ledger. A kind already marked complete is skipped;
// a running or failed kind is re-read and the agent's idempotency
// primitives noop rows imported by a prior attempt.
//
// Run this before deploying a panel build that carries the Phase 7-A
// table-drop migrations: those drops refuse to run while any non-deleted
// mailbox still has legacy rows without a complete ledger. Use
// `phpanelctl audit-webmail-migration` to confirm no mailbox would
// block the drops before deploying.
//
// Modes:
//   - default: dry-run. Counts legacy rows for each kind, reports a
//     plan, never writes ledger or agent.
//   - --apply: migrates each kind to the agent and updates the ledger.
//   - --tenant <accounts.id>: required.
//   - --email-account <email_accounts.id>: optional, narrows to one
//     mailbox within the tenant.
//   - --all-active: with --apply only, processes every active
//     email account whose parent accounts.status is not 'deleted'
//     and whose accounts.node_id is set.
//
// Advisory locking: every apply run acquires a Postgres advisory
// lock keyed on a stable hash of the email_account_id. A second
// run for the same email account exits immediately with a clear
// "migration already running" error. Stale `running` ledger rows
// from a crashed run get resumed instead of blocked.

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/db"
)

const (
	migrateAdvisoryLockNamespace int32 = 0x77656d6c // "weml"

	migrateExitOK            = 0
	migrateExitValidationErr = 1
	migrateExitRuntimeErr    = 2
)

var migrateLedgerKinds = []string{
	"addressbook",
	"contact",
	"recipient",
	"calendar",
	"event",
	"upload",
	"draft",
}

type migrateFlags struct {
	tenant       string
	emailAccount string
	allActive    bool
	apply        bool
	configPath   string
	auditLog     string
}

func runMigrateWebmailTenant(args []string) error {
	return runMigrateWebmailTenantWithIO(args, os.Stdout, os.Stderr, openMigratorDB, openMigratorAgent)
}

type migrateDB interface {
	QueryContext(ctx context.Context, query string, args ...any) (migrateRows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) migrateRow
	ExecContext(ctx context.Context, query string, args ...any) (migrateExecResult, error)
	LockConn(ctx context.Context) (migrateLockConn, error)
}

type migrateExecResult interface {
	RowsAffected() (int64, error)
}

type migrateRows interface {
	Close() error
	Next() bool
	Scan(dest ...any) error
	Err() error
}

type migrateRow interface {
	Scan(dest ...any) error
}

type migrateLockConn interface {
	QueryRowContext(ctx context.Context, query string, args ...any) migrateRow
	Close() error
}

type sqlMigrateDB struct {
	db *sql.DB
}

func (s sqlMigrateDB) QueryContext(ctx context.Context, query string, args ...any) (migrateRows, error) {
	return s.db.QueryContext(ctx, query, args...)
}

func (s sqlMigrateDB) QueryRowContext(ctx context.Context, query string, args ...any) migrateRow {
	return s.db.QueryRowContext(ctx, query, args...)
}

func (s sqlMigrateDB) ExecContext(ctx context.Context, query string, args ...any) (migrateExecResult, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s sqlMigrateDB) LockConn(ctx context.Context) (migrateLockConn, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	return sqlMigrateLockConn{conn: conn}, nil
}

type sqlMigrateLockConn struct {
	conn *sql.Conn
}

func (c sqlMigrateLockConn) QueryRowContext(ctx context.Context, query string, args ...any) migrateRow {
	return c.conn.QueryRowContext(ctx, query, args...)
}

func (c sqlMigrateLockConn) Close() error {
	return c.conn.Close()
}

// dbOpener is the seam tests inject to bypass the real Postgres
// connection. Production wires openMigratorDB.
type dbOpener func(configPath string) (migrateDB, func() error, error)

// agentOpener is the seam tests inject to bypass dialing the real
// agent over mTLS. Production wires openMigratorAgent.
type agentOpener func(configPath string, db migrateDB, nodeID uuid.UUID) (migrateAgentClient, func() error, error)

func runMigrateWebmailTenantWithIO(args []string, stdout, stderr io.Writer, openDB dbOpener, openAgent agentOpener) error {
	cfg, err := parseMigrateFlags(args, stderr)
	if err != nil {
		return err
	}
	if cfg.tenant == "" {
		_, _ = fmt.Fprintln(stderr, "migrate-webmail-tenant: --tenant is required")
		return migrateValidationError("missing tenant")
	}
	if _, err := uuid.Parse(cfg.tenant); err != nil {
		_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: --tenant must be a UUID: %v\n", err)
		return migrateValidationError("invalid tenant")
	}
	if cfg.emailAccount != "" {
		if _, err := uuid.Parse(cfg.emailAccount); err != nil {
			_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: --email-account must be a UUID: %v\n", err)
			return migrateValidationError("invalid email account")
		}
	}
	if cfg.allActive && !cfg.apply {
		_, _ = fmt.Fprintln(stderr, "migrate-webmail-tenant: --all-active requires --apply")
		return migrateValidationError("all-active without apply")
	}
	if cfg.allActive && cfg.emailAccount != "" {
		_, _ = fmt.Fprintln(stderr, "migrate-webmail-tenant: --all-active and --email-account are mutually exclusive")
		return migrateValidationError("conflicting selectors")
	}

	database, closeDB, err := openDB(cfg.configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: open database: %v\n", err)
		return migrateRuntimeError("open db", err)
	}
	if closeDB == nil {
		closeDB = func() error { return nil }
	}

	runErr := func() error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		mailboxes, err := selectMigrateTargets(ctx, database, cfg)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: select targets: %v\n", err)
			return migrateRuntimeError("select targets", err)
		}
		if len(mailboxes) == 0 {
			_, _ = fmt.Fprintln(stdout, "migrate-webmail-tenant: no mailboxes match the requested selectors")
			return nil
		}

		for _, mb := range mailboxes {
			if err := walkMailbox(ctx, database, cfg, mb, stdout, openAgent); err != nil {
				_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: mailbox %s: %v\n", mb.id, err)
				return migrateRuntimeError("walk mailbox", err)
			}
		}
		return nil
	}()

	if err := closeDB(); err != nil {
		_, _ = fmt.Fprintf(stderr, "migrate-webmail-tenant: close database: %v\n", err)
		if runErr == nil {
			return migrateRuntimeError("close db", err)
		}
	}
	return runErr
}

func parseMigrateFlags(args []string, stderr io.Writer) (migrateFlags, error) {
	fs := flag.NewFlagSet("migrate-webmail-tenant", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tenant := fs.String("tenant", "", "tenant accounts.id whose webmail rows to migrate")
	emailAccount := fs.String("email-account", "", "narrow to one email_accounts.id (optional)")
	allActive := fs.Bool("all-active", false, "migrate every active email account under the tenant (requires --apply)")
	apply := fs.Bool("apply", false, "perform writes; default is read-only dry-run")
	configPath := fs.String("config", "/etc/phpanel/core.yaml", "panel config path")
	auditLog := fs.String("audit-log", "/var/log/phpanel/webmail-migrate.log", "audit log append path")
	if err := fs.Parse(args); err != nil {
		return migrateFlags{}, migrateValidationCause("parse flags", err)
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "migrate-webmail-tenant: unexpected positional arguments")
		return migrateFlags{}, migrateValidationError("positional arguments")
	}
	return migrateFlags{
		tenant:       strings.TrimSpace(*tenant),
		emailAccount: strings.TrimSpace(*emailAccount),
		allActive:    *allActive,
		apply:        *apply,
		configPath:   strings.TrimSpace(*configPath),
		auditLog:     strings.TrimSpace(*auditLog),
	}, nil
}

// migrateTarget is one email account the migrator will walk.
type migrateTarget struct {
	id            uuid.UUID
	accountID     uuid.UUID
	mailbox       string
	localPart     string
	domain        string
	nodeID        uuid.UUID
	emailStatus   string
	accountStatus string
}

func selectMigrateTargets(ctx context.Context, database migrateDB, cfg migrateFlags) ([]migrateTarget, error) {
	const baseQuery = `
SELECT ea.id,
       a.id,
       lower(ea.local_part),
       lower(d.name),
       a.node_id,
       ea.status,
       a.status
  FROM email_accounts ea
  JOIN accounts a ON a.id = ea.account_id
  JOIN domains  d ON d.id = ea.domain_id
                 AND d.account_id = a.id
 WHERE a.id = $1
   AND ea.status <> 'deleted'
   AND a.status  <> 'deleted'`

	args := []any{cfg.tenant}
	q := baseQuery
	if cfg.emailAccount != "" {
		q += "\n   AND ea.id = $2"
		args = append(args, cfg.emailAccount)
	}
	if cfg.allActive {
		q += "\n   AND ea.status = 'active'"
	}
	q += "\n ORDER BY ea.id ASC"

	rows, err := database.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query targets: %w", err)
	}

	var out []migrateTarget
	for rows.Next() {
		var (
			t      migrateTarget
			nodeID sql.NullString
		)
		if err := rows.Scan(&t.id, &t.accountID, &t.localPart, &t.domain, &nodeID, &t.emailStatus, &t.accountStatus); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		if t.emailStatus == "deleted" || t.accountStatus == "deleted" {
			continue
		}
		if cfg.allActive && t.emailStatus != "active" {
			continue
		}
		if !nodeID.Valid || strings.TrimSpace(nodeID.String) == "" {
			continue
		}
		parsedNode, err := uuid.Parse(nodeID.String)
		if err != nil {
			return nil, closeRowsAfterError(rows, fmt.Errorf("parse node_id for %s: %w", t.id, err))
		}
		t.nodeID = parsedNode
		t.mailbox = t.localPart + "@" + t.domain
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close target rows: %w", err)
	}
	if !cfg.allActive && cfg.emailAccount == "" && len(out) > 1 {
		// Without --all-active the operator must scope the run; the
		// CLI refuses a tenant with multiple mailboxes to keep the
		// blast radius explicit.
		return nil, fmt.Errorf("tenant %s has %d eligible mailboxes; pass --email-account or --all-active --apply", cfg.tenant, len(out))
	}
	return out, nil
}

func walkMailbox(ctx context.Context, database migrateDB, cfg migrateFlags, mb migrateTarget, stdout io.Writer, openAgent agentOpener) (err error) {
	if !cfg.apply {
		return runMigrateDryRun(ctx, database, mb, stdout)
	}
	if openAgent == nil {
		return errors.New("migrate-webmail-tenant: apply mode requires an agent opener")
	}

	lockKey := advisoryLockKey(mb.id)
	release, err := acquireMigrateLock(ctx, database, lockKey)
	if err != nil {
		return fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		if releaseErr := release(context.Background()); releaseErr != nil {
			if err == nil {
				err = fmt.Errorf("release advisory lock: %w", releaseErr)
			} else {
				err = fmt.Errorf("%w; release advisory lock: %v", err, releaseErr)
			}
		}
	}()

	ledger, err := loadMigrationLedger(ctx, database, mb.accountID, mb.id)
	if err != nil {
		return fmt.Errorf("load migration ledger: %w", err)
	}

	agent, closeAgent, err := openAgent(cfg.configPath, database, mb.nodeID)
	if err != nil {
		return fmt.Errorf("open agent client: %w", err)
	}
	defer func() {
		if closeErr := closeAgent(); closeErr != nil {
			if err == nil {
				err = fmt.Errorf("close agent client: %w", closeErr)
			} else {
				err = fmt.Errorf("%w; close agent client: %v", err, closeErr)
			}
		}
	}()

	_, _ = fmt.Fprintf(stdout, "migrate-webmail-tenant: mailbox=%s node=%s apply start\n", mb.mailbox, mb.nodeID)

	for _, fn := range applyKindOrder {
		if err := fn(ctx, database, agent, mb, ledger, stdout); err != nil {
			return err
		}
	}
	return nil
}

// applyKindOrder runs ledger kinds in the order the spec requires:
// addressbook before contact (the contact resource path depends on
// the collection slug); calendar before event for the same reason;
// recipient is independent of CardDAV state; upload before draft so
// every X-PHPanel-Attachment-SHA256 a draft references is already on
// disk in the agent's `.draft-blobs/` store by the time ImportDraft
// runs.
var applyKindOrder = []applyKindFunc{
	applyAddressbookKind,
	applyContactKind,
	applyRecipientKind,
	applyCalendarKind,
	applyEventKind,
	applyUploadKind,
	applyDraftKind,
}

type applyKindFunc func(ctx context.Context, db migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error

func runMigrateDryRun(ctx context.Context, database migrateDB, mb migrateTarget, stdout io.Writer) error {
	counts := map[string]int64{}
	for _, kind := range migrateLedgerKinds {
		n, err := countLegacyRows(ctx, database, kind, mb.id)
		if err != nil {
			return fmt.Errorf("count %s: %w", kind, err)
		}
		counts[kind] = n
	}
	_, _ = fmt.Fprintf(stdout, "migrate-webmail-tenant: dry-run mailbox=%s node=%s\n", mb.mailbox, mb.nodeID)
	for _, kind := range migrateLedgerKinds {
		_, _ = fmt.Fprintf(stdout, "  %-12s rows=%d\n", kind, counts[kind])
	}
	return nil
}

func countLegacyRows(ctx context.Context, database migrateDB, kind string, emailAccountID uuid.UUID) (int64, error) {
	var q string
	switch kind {
	case "addressbook":
		q = `SELECT count(*) FROM webmail_addressbook WHERE email_account_id = $1`
	case "contact":
		q = `SELECT count(*) FROM webmail_contact WHERE email_account_id = $1`
	case "recipient":
		q = `SELECT count(*) FROM webmail_recipient_history WHERE email_account_id = $1`
	case "calendar":
		q = `SELECT count(*) FROM webmail_calendar WHERE email_account_id = $1`
	case "event":
		q = `SELECT count(*) FROM webmail_event WHERE email_account_id = $1`
	case "draft":
		q = `SELECT count(*) FROM webmail_draft WHERE email_account_id = $1`
	case "upload":
		q = `SELECT count(*) FROM webmail_upload WHERE email_account_id = $1`
	default:
		return 0, fmt.Errorf("unknown kind %q", kind)
	}
	var n int64
	err := database.QueryRowContext(ctx, q, emailAccountID).Scan(&n)
	return n, err
}

type migrationLedgerRow struct {
	kind          string
	cursor        string
	status        string
	rowCount      int64
	lastErrorCode string
}

func loadMigrationLedger(ctx context.Context, database migrateDB, tenantID, emailAccountID uuid.UUID) (map[string]migrationLedgerRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT kind,
       cursor,
       status,
       row_count,
       COALESCE(last_error_code, '')
  FROM webmail_migration_ledger
 WHERE tenant_id = $1
   AND email_account_id = $2`, tenantID, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query ledger: %w", err)
	}

	ledger := make(map[string]migrationLedgerRow)
	for rows.Next() {
		var row migrationLedgerRow
		if err := rows.Scan(&row.kind, &row.cursor, &row.status, &row.rowCount, &row.lastErrorCode); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		ledger[row.kind] = row
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close ledger rows: %w", err)
	}
	return ledger, nil
}

func closeRowsAfterError(rows migrateRows, err error) error {
	if closeErr := rows.Close(); closeErr != nil {
		return fmt.Errorf("%w (close rows: %v)", err, closeErr)
	}
	return err
}

// advisoryLockKey hashes the email account UUID into a 32-bit value
// the Postgres advisory-lock primitive accepts. The namespace
// constant guards against collisions with other advisory-lock
// users in the database.
func advisoryLockKey(emailAccountID uuid.UUID) int64 {
	h := fnv.New32a()
	h.Write(emailAccountID[:])
	key := h.Sum32()
	combined := uint64(uint32(migrateAdvisoryLockNamespace))<<32 | uint64(key)
	return int64(combined) // #nosec G115 -- intentional uint64 reinterpretation; sign carries no meaning here.
}

func acquireMigrateLock(ctx context.Context, database migrateDB, key int64) (func(context.Context) error, error) {
	conn, err := database.LockConn(ctx)
	if err != nil {
		return nil, fmt.Errorf("open advisory-lock connection: %w", err)
	}

	var acquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&acquired); err != nil {
		return nil, closeLockConnAfterError(conn, err)
	}
	if !acquired {
		if err := conn.Close(); err != nil {
			return nil, fmt.Errorf("migration already running for this email account (advisory lock held); close lock connection: %w", err)
		}
		return nil, errors.New("migration already running for this email account (advisory lock held)")
	}
	return func(ctx context.Context) error {
		var unlocked bool
		unlockErr := conn.QueryRowContext(ctx, "SELECT pg_advisory_unlock($1)", key).Scan(&unlocked)
		closeErr := conn.Close()
		if unlockErr != nil {
			if closeErr != nil {
				return fmt.Errorf("unlock advisory lock: %w; close lock connection: %v", unlockErr, closeErr)
			}
			return unlockErr
		}
		if !unlocked {
			if closeErr != nil {
				return fmt.Errorf("advisory lock was not held at release; close lock connection: %v", closeErr)
			}
			return errors.New("advisory lock was not held at release")
		}
		if closeErr != nil {
			return fmt.Errorf("close lock connection: %w", closeErr)
		}
		return nil
	}, nil
}

func closeLockConnAfterError(conn migrateLockConn, err error) error {
	if closeErr := conn.Close(); closeErr != nil {
		return fmt.Errorf("%w (close lock connection: %v)", err, closeErr)
	}
	return err
}

// openMigratorDB is the production dbOpener. It reuses the existing
// panel config + db.Connect helper so the subcommand reads from the
// same DATABASE_URL the daemon does. The configPath argument is kept
// for the staged CLI flag surface until config file loading exists;
// today the env-based loader is the source of truth.
func openMigratorDB(_ string) (migrateDB, func() error, error) {
	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		return nil, nil, errors.New("DATABASE_URL is required")
	}
	database, err := db.Connect(cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("connect database: %w", err)
	}
	return sqlMigrateDB{db: database}, database.Close, nil
}

func migrateValidationError(reason string) error {
	return &migrateError{reason: reason, exitCode: migrateExitValidationErr}
}

func migrateValidationCause(reason string, cause error) error {
	return &migrateError{reason: reason, cause: cause, exitCode: migrateExitValidationErr}
}

func migrateRuntimeError(reason string, cause error) error {
	return &migrateError{reason: reason, cause: cause, exitCode: migrateExitRuntimeErr}
}

// migrateError carries the exit code the dispatcher should return.
type migrateError struct {
	reason   string
	cause    error
	exitCode int
}

func (e *migrateError) Error() string {
	if e.cause != nil {
		return e.reason + ": " + e.cause.Error()
	}
	return e.reason
}

func (e *migrateError) Unwrap() error { return e.cause }

// ExitCode returns the dispatcher exit code so main.go can map a
// validation failure to status 1 vs a runtime failure to status 2.
func (e *migrateError) ExitCode() int { return e.exitCode }
