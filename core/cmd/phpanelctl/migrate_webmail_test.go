package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

func TestMigrateExitCodeForError(t *testing.T) {
	if got := exitCodeForError(nil); got != migrateExitOK {
		t.Fatalf("nil error exit code = %d, want %d", got, migrateExitOK)
	}
	if got := exitCodeForError(migrateValidationError("bad flags")); got != migrateExitValidationErr {
		t.Fatalf("validation exit code = %d, want %d", got, migrateExitValidationErr)
	}
	if got := exitCodeForError(migrateRuntimeError("db", errors.New("down"))); got != migrateExitRuntimeErr {
		t.Fatalf("runtime exit code = %d, want %d", got, migrateExitRuntimeErr)
	}
	if got := exitCodeForError(errors.New("plain")); got != 1 {
		t.Fatalf("plain error exit code = %d, want 1", got)
	}
}

func TestOpenMigratorDBDoesNotOverrideDBConnectPoolConfig(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "migrate_webmail.go", nil, 0)
	if err != nil {
		t.Fatalf("parse migrate_webmail.go: %v", err)
	}

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == "openMigratorDB" {
			fn = f
			break
		}
	}
	if fn == nil {
		t.Fatal("openMigratorDB not found")
	}

	forbiddenSetters := map[string]struct{}{
		"SetMaxOpenConns":    {},
		"SetMaxIdleConns":    {},
		"SetConnMaxLifetime": {},
		"SetConnMaxIdleTime": {},
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if _, forbidden := forbiddenSetters[sel.Sel.Name]; forbidden {
			pos := fset.Position(sel.Sel.Pos())
			t.Errorf("openMigratorDB must leave pool config to db.Connect, found %s at %s", sel.Sel.Name, pos)
		}
		return true
	})
}

func TestRunMigrateWebmailTenantRejectsAllActiveDryRunBeforeDB(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opened := false
	err := runMigrateWebmailTenantWithIO([]string{
		"--tenant", uuid.NewString(),
		"--all-active",
	}, &stdout, &stderr, func(string) (migrateDB, func() error, error) {
		opened = true
		return nil, nil, nil
	}, nil)
	if err == nil {
		t.Fatal("--all-active without --apply must fail")
	}
	if opened {
		t.Fatal("validation failure opened the database")
	}
	if got := exitCodeForError(err); got != migrateExitValidationErr {
		t.Fatalf("exit code = %d, want %d", got, migrateExitValidationErr)
	}
	if !strings.Contains(stderr.String(), "--all-active requires --apply") {
		t.Fatalf("stderr missing validation message: %q", stderr.String())
	}
}

func TestRunMigrateWebmailTenantClosesDB(t *testing.T) {
	tenantID := uuid.New()
	rows := &fakeMigrateRows{}
	closed := false
	var stdout, stderr bytes.Buffer
	err := runMigrateWebmailTenantWithIO([]string{
		"--tenant", tenantID.String(),
	}, &stdout, &stderr, func(string) (migrateDB, func() error, error) {
		return fakeMigrateDB{
			queryFunc: func(context.Context, string, ...any) (migrateRows, error) {
				return rows, nil
			},
		}, func() error {
			closed = true
			return nil
		}, nil
	}, nil)
	if err != nil {
		t.Fatalf("run returned error: %v; stderr=%q", err, stderr.String())
	}
	if !closed {
		t.Fatal("database close function was not called")
	}
	if !rows.closed {
		t.Fatal("target rows were not closed")
	}
	if !strings.Contains(stdout.String(), "no mailboxes match") {
		t.Fatalf("stdout missing no-match message: %q", stdout.String())
	}
}

func TestRunMigrateWebmailTenantCloseFailureIsRuntimeError(t *testing.T) {
	tenantID := uuid.New()
	closeErr := errors.New("close failed")
	var stdout, stderr bytes.Buffer
	err := runMigrateWebmailTenantWithIO([]string{
		"--tenant", tenantID.String(),
	}, &stdout, &stderr, func(string) (migrateDB, func() error, error) {
		return fakeMigrateDB{
			queryFunc: func(context.Context, string, ...any) (migrateRows, error) {
				return &fakeMigrateRows{}, nil
			},
		}, func() error {
			return closeErr
		}, nil
	}, nil)
	if err == nil {
		t.Fatal("close failure must be returned")
	}
	if got := exitCodeForError(err); got != migrateExitRuntimeErr {
		t.Fatalf("exit code = %d, want %d", got, migrateExitRuntimeErr)
	}
	if !strings.Contains(stderr.String(), "close database: close failed") {
		t.Fatalf("stderr missing close failure: %q", stderr.String())
	}
}

func TestSelectMigrateTargetsFiltersInactiveEmailAccountsAndMissingNode(t *testing.T) {
	tenantID := uuid.New()
	activeEmailID := uuid.New()
	suspendedEmailID := uuid.New()
	missingNodeEmailID := uuid.New()
	nodeID := uuid.New()
	rows := &fakeMigrateRows{rows: [][]any{
		{activeEmailID, tenantID, "alice", "example.com", sql.NullString{String: nodeID.String(), Valid: true}, "active", "suspended"},
		{suspendedEmailID, tenantID, "bob", "example.com", sql.NullString{String: nodeID.String(), Valid: true}, "suspended", "active"},
		{missingNodeEmailID, tenantID, "carol", "example.com", sql.NullString{}, "active", "active"},
	}}
	var gotQuery string
	var gotArgs []any
	targets, err := selectMigrateTargets(context.Background(), fakeMigrateDB{
		queryFunc: func(_ context.Context, query string, args ...any) (migrateRows, error) {
			gotQuery = query
			gotArgs = append([]any(nil), args...)
			return rows, nil
		},
	}, migrateFlags{tenant: tenantID.String(), allActive: true})
	if err != nil {
		t.Fatalf("select targets returned error: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("target count = %d, want 1: %#v", len(targets), targets)
	}
	if targets[0].id != activeEmailID {
		t.Fatalf("selected email id = %s, want %s", targets[0].id, activeEmailID)
	}
	if targets[0].mailbox != "alice@example.com" {
		t.Fatalf("mailbox = %q, want alice@example.com", targets[0].mailbox)
	}
	if !strings.Contains(gotQuery, "ea.status = 'active'") {
		t.Fatalf("query does not enforce active email status:\n%s", gotQuery)
	}
	if len(gotArgs) != 1 || gotArgs[0] != tenantID.String() {
		t.Fatalf("query args = %#v, want tenant id only", gotArgs)
	}
	if !rows.closed {
		t.Fatal("rows were not closed")
	}
}

func TestSelectMigrateTargetsAllowsExplicitSuspendedMailbox(t *testing.T) {
	tenantID := uuid.New()
	emailID := uuid.New()
	nodeID := uuid.New()
	rows := &fakeMigrateRows{rows: [][]any{
		{emailID, tenantID, "paused", "example.com", sql.NullString{String: nodeID.String(), Valid: true}, "suspended", "active"},
	}}
	var gotQuery string
	var gotArgs []any
	targets, err := selectMigrateTargets(context.Background(), fakeMigrateDB{
		queryFunc: func(_ context.Context, query string, args ...any) (migrateRows, error) {
			gotQuery = query
			gotArgs = append([]any(nil), args...)
			return rows, nil
		},
	}, migrateFlags{tenant: tenantID.String(), emailAccount: emailID.String()})
	if err != nil {
		t.Fatalf("select targets returned error: %v", err)
	}
	if len(targets) != 1 || targets[0].id != emailID {
		t.Fatalf("targets = %#v, want explicit suspended mailbox", targets)
	}
	if strings.Contains(gotQuery, "ea.status = 'active'") {
		t.Fatalf("explicit mailbox query must not require active status:\n%s", gotQuery)
	}
	if len(gotArgs) != 2 || gotArgs[0] != tenantID.String() || gotArgs[1] != emailID.String() {
		t.Fatalf("query args = %#v", gotArgs)
	}
}

func TestSelectMigrateTargetsRequiresExplicitScopeForMultipleMailboxes(t *testing.T) {
	tenantID := uuid.New()
	nodeID := uuid.New()
	rows := &fakeMigrateRows{rows: [][]any{
		{uuid.New(), tenantID, "alice", "example.com", sql.NullString{String: nodeID.String(), Valid: true}, "active", "active"},
		{uuid.New(), tenantID, "bob", "example.com", sql.NullString{String: nodeID.String(), Valid: true}, "active", "active"},
	}}
	_, err := selectMigrateTargets(context.Background(), fakeMigrateDB{
		queryFunc: func(context.Context, string, ...any) (migrateRows, error) {
			return rows, nil
		},
	}, migrateFlags{tenant: tenantID.String()})
	if err == nil {
		t.Fatal("multiple mailboxes without --email-account or --all-active must fail")
	}
	if !strings.Contains(err.Error(), "has 2 eligible mailboxes") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rows.closed {
		t.Fatal("rows were not closed")
	}
}

func TestRunMigrateDryRunCountsAllKinds(t *testing.T) {
	emailID := uuid.New()
	nodeID := uuid.New()
	counts := map[string]int64{
		"webmail_addressbook":       1,
		"webmail_contact":           2,
		"webmail_recipient_history": 3,
		"webmail_calendar":          4,
		"webmail_event":             5,
		"webmail_draft":             6,
		"webmail_upload":            7,
	}
	var queries []string
	database := fakeMigrateDB{
		rowFunc: func(_ context.Context, query string, args ...any) migrateRow {
			queries = append(queries, query)
			if len(args) != 1 || args[0] != emailID {
				return fakeMigrateRow{err: fmt.Errorf("args = %#v, want email id", args)}
			}
			for table, count := range counts {
				if strings.Contains(query, table) {
					return fakeMigrateRow{values: []any{count}}
				}
			}
			return fakeMigrateRow{err: fmt.Errorf("unexpected query: %s", query)}
		},
	}
	var stdout bytes.Buffer
	err := runMigrateDryRun(context.Background(), database, migrateTarget{
		id:      emailID,
		mailbox: "alice@example.com",
		nodeID:  nodeID,
	}, &stdout)
	if err != nil {
		t.Fatalf("dry-run returned error: %v", err)
	}
	if len(queries) != len(migrateLedgerKinds) {
		t.Fatalf("query count = %d, want %d", len(queries), len(migrateLedgerKinds))
	}
	out := stdout.String()
	for _, want := range []string{
		"addressbook  rows=1",
		"contact      rows=2",
		"recipient    rows=3",
		"calendar     rows=4",
		"event        rows=5",
		"upload       rows=7",
		"draft        rows=6",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry-run output missing %q:\n%s", want, out)
		}
	}
}

func TestAcquireMigrateLockReleasesLock(t *testing.T) {
	key := int64(12345)
	var calls []string
	lockConn := &fakeMigrateLockConn{
		rowFunc: func(_ context.Context, query string, args ...any) migrateRow {
			calls = append(calls, query)
			if len(args) != 1 || args[0] != key {
				return fakeMigrateRow{err: fmt.Errorf("args = %#v, want key", args)}
			}
			switch query {
			case "SELECT pg_try_advisory_lock($1)":
				return fakeMigrateRow{values: []any{true}}
			case "SELECT pg_advisory_unlock($1)":
				return fakeMigrateRow{values: []any{true}}
			default:
				return fakeMigrateRow{err: fmt.Errorf("unexpected query: %s", query)}
			}
		},
	}
	database := fakeMigrateDB{
		lockConnFunc: func(context.Context) (migrateLockConn, error) {
			return lockConn, nil
		},
	}
	release, err := acquireMigrateLock(context.Background(), database, key)
	if err != nil {
		t.Fatalf("acquire returned error: %v", err)
	}
	if err := release(context.Background()); err != nil {
		t.Fatalf("release returned error: %v", err)
	}
	if len(calls) != 2 || calls[0] != "SELECT pg_try_advisory_lock($1)" || calls[1] != "SELECT pg_advisory_unlock($1)" {
		t.Fatalf("calls = %#v", calls)
	}
	if !lockConn.closed {
		t.Fatal("lock connection was not closed")
	}
}

func TestAcquireMigrateLockHeldReturnsClearError(t *testing.T) {
	lockConn := &fakeMigrateLockConn{
		rowFunc: func(context.Context, string, ...any) migrateRow {
			return fakeMigrateRow{values: []any{false}}
		},
	}
	_, err := acquireMigrateLock(context.Background(), fakeMigrateDB{
		lockConnFunc: func(context.Context) (migrateLockConn, error) {
			return lockConn, nil
		},
	}, 1)
	if err == nil {
		t.Fatal("held lock must return an error")
	}
	if !strings.Contains(err.Error(), "migration already running") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !lockConn.closed {
		t.Fatal("held-lock path did not close the lock connection")
	}
}

func TestWalkMailboxApplyRequiresAgentOpener(t *testing.T) {
	tenantID := uuid.New()
	emailID := uuid.New()
	nodeID := uuid.New()
	lockConn := &fakeMigrateLockConn{
		rowFunc: func(_ context.Context, query string, _ ...any) migrateRow {
			switch query {
			case "SELECT pg_try_advisory_lock($1)":
				return fakeMigrateRow{values: []any{true}}
			case "SELECT pg_advisory_unlock($1)":
				return fakeMigrateRow{values: []any{true}}
			default:
				return fakeMigrateRow{err: fmt.Errorf("unexpected query: %s", query)}
			}
		},
	}
	database := fakeMigrateDB{
		lockConnFunc: func(context.Context) (migrateLockConn, error) {
			return lockConn, nil
		},
	}
	var stdout bytes.Buffer
	err := walkMailbox(context.Background(), database, migrateFlags{apply: true}, migrateTarget{
		id:        emailID,
		accountID: tenantID,
		mailbox:   "alice@example.com",
		nodeID:    nodeID,
	}, &stdout, nil)
	if err == nil {
		t.Fatal("apply with nil agent opener must fail before doing work")
	}
	if !strings.Contains(err.Error(), "apply mode requires an agent opener") {
		t.Fatalf("unexpected error: %v", err)
	}
}

type fakeMigrateDB struct {
	queryFunc    func(context.Context, string, ...any) (migrateRows, error)
	rowFunc      func(context.Context, string, ...any) migrateRow
	execFunc     func(context.Context, string, ...any) (migrateExecResult, error)
	lockConnFunc func(context.Context) (migrateLockConn, error)
}

type fakeMigrateExecResult struct {
	rowsAffected int64
}

func (r fakeMigrateExecResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

func (f fakeMigrateDB) ExecContext(ctx context.Context, query string, args ...any) (migrateExecResult, error) {
	if f.execFunc == nil {
		return nil, fmt.Errorf("unexpected exec: %s", query)
	}
	return f.execFunc(ctx, query, args...)
}

func (f fakeMigrateDB) QueryContext(ctx context.Context, query string, args ...any) (migrateRows, error) {
	if f.queryFunc == nil {
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
	return f.queryFunc(ctx, query, args...)
}

func (f fakeMigrateDB) QueryRowContext(ctx context.Context, query string, args ...any) migrateRow {
	if f.rowFunc == nil {
		return fakeMigrateRow{err: fmt.Errorf("unexpected row query: %s", query)}
	}
	return f.rowFunc(ctx, query, args...)
}

func (f fakeMigrateDB) LockConn(ctx context.Context) (migrateLockConn, error) {
	if f.lockConnFunc == nil {
		return nil, errors.New("unexpected lock connection")
	}
	return f.lockConnFunc(ctx)
}

type fakeMigrateLockConn struct {
	rowFunc  func(context.Context, string, ...any) migrateRow
	closeErr error
	closed   bool
}

func (c *fakeMigrateLockConn) QueryRowContext(ctx context.Context, query string, args ...any) migrateRow {
	if c.rowFunc == nil {
		return fakeMigrateRow{err: fmt.Errorf("unexpected lock query: %s", query)}
	}
	return c.rowFunc(ctx, query, args...)
}

func (c *fakeMigrateLockConn) Close() error {
	c.closed = true
	return c.closeErr
}

type fakeMigrateRows struct {
	rows     [][]any
	idx      int
	err      error
	closeErr error
	closed   bool
}

func (r *fakeMigrateRows) Close() error {
	r.closed = true
	return r.closeErr
}

func (r *fakeMigrateRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeMigrateRows) Scan(dest ...any) error {
	if r.idx == 0 || r.idx > len(r.rows) {
		return errors.New("scan called before Next")
	}
	return assignFakeValues(dest, r.rows[r.idx-1])
}

func (r *fakeMigrateRows) Err() error {
	return r.err
}

type fakeMigrateRow struct {
	values []any
	err    error
}

func (r fakeMigrateRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return assignFakeValues(dest, r.values)
}

func assignFakeValues(dest []any, values []any) error {
	if len(dest) != len(values) {
		return fmt.Errorf("scan destination count = %d, value count = %d", len(dest), len(values))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *uuid.UUID:
			switch v := values[i].(type) {
			case uuid.UUID:
				*d = v
			case string:
				parsed, err := uuid.Parse(v)
				if err != nil {
					return err
				}
				*d = parsed
			default:
				return fmt.Errorf("value %d has type %T, want uuid.UUID", i, values[i])
			}
		case *sql.NullString:
			switch v := values[i].(type) {
			case sql.NullString:
				*d = v
			case string:
				*d = sql.NullString{String: v, Valid: true}
			case nil:
				*d = sql.NullString{}
			default:
				return fmt.Errorf("value %d has type %T, want sql.NullString", i, values[i])
			}
		case *string:
			switch v := values[i].(type) {
			case string:
				*d = v
			default:
				return fmt.Errorf("value %d has type %T, want string", i, values[i])
			}
		case *int64:
			switch v := values[i].(type) {
			case int64:
				*d = v
			case int:
				*d = int64(v)
			default:
				return fmt.Errorf("value %d has type %T, want int64", i, values[i])
			}
		case *bool:
			v, ok := values[i].(bool)
			if !ok {
				return fmt.Errorf("value %d has type %T, want bool", i, values[i])
			}
			*d = v
		case *[]byte:
			switch v := values[i].(type) {
			case []byte:
				*d = append([]byte(nil), v...)
			case string:
				*d = []byte(v)
			default:
				return fmt.Errorf("value %d has type %T, want []byte", i, values[i])
			}
		case *time.Time:
			v, ok := values[i].(time.Time)
			if !ok {
				return fmt.Errorf("value %d has type %T, want time.Time", i, values[i])
			}
			*d = v
		case *pq.StringArray:
			switch v := values[i].(type) {
			case []string:
				*d = pq.StringArray(append([]string(nil), v...))
			case pq.StringArray:
				*d = append(pq.StringArray(nil), v...)
			case nil:
				*d = pq.StringArray{}
			default:
				return fmt.Errorf("value %d has type %T, want pq.StringArray or []string", i, values[i])
			}
		default:
			return fmt.Errorf("unsupported scan destination %d: %T", i, dest[i])
		}
	}
	return nil
}
