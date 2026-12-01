package db

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAcquireMigrationSerializeLockReleasesAndCloses(t *testing.T) {
	conn := &fakeMigrationLockConn{}

	release, err := acquireMigrationSerializeLock(t.Context(), func(context.Context) (migrationLockConn, error) {
		return conn, nil
	})
	if err != nil {
		t.Fatalf("acquireMigrationSerializeLock() error = %v", err)
	}
	requireMigrationLockCalls(t, conn.calls, []string{"SELECT pg_advisory_lock($1)"})
	requireMigrationLockArg(t, conn.args[0])

	release()

	requireMigrationLockCalls(t, conn.calls, []string{
		"SELECT pg_advisory_lock($1)",
		"SELECT pg_advisory_unlock($1)",
		"close",
	})
	requireMigrationLockArg(t, conn.args[1])
}

func TestAcquireMigrationSerializeLockClosesOnLockFailure(t *testing.T) {
	lockErr := errors.New("lock failed")
	conn := &fakeMigrationLockConn{
		execErrs: map[string]error{"SELECT pg_advisory_lock($1)": lockErr},
	}

	release, err := acquireMigrationSerializeLock(t.Context(), func(context.Context) (migrationLockConn, error) {
		return conn, nil
	})
	if release != nil {
		t.Fatal("release func should be nil when lock acquisition fails")
	}
	if !errors.Is(err, lockErr) {
		t.Fatalf("error = %v, want wrapped %v", err, lockErr)
	}
	if !strings.Contains(err.Error(), "acquire migration advisory lock") {
		t.Fatalf("error = %q, want advisory-lock context", err.Error())
	}
	requireMigrationLockCalls(t, conn.calls, []string{
		"SELECT pg_advisory_lock($1)",
		"close",
	})
}

func TestAcquireMigrationSerializeLockReturnsConnError(t *testing.T) {
	connErr := errors.New("conn failed")

	release, err := acquireMigrationSerializeLock(t.Context(), func(context.Context) (migrationLockConn, error) {
		return nil, connErr
	})
	if release != nil {
		t.Fatal("release func should be nil when connection acquisition fails")
	}
	if !errors.Is(err, connErr) {
		t.Fatalf("error = %v, want wrapped %v", err, connErr)
	}
	if !strings.Contains(err.Error(), "acquire migrate lock conn") {
		t.Fatalf("error = %q, want connection context", err.Error())
	}
}

func TestAcquireMigrationSerializeLockClosesAfterUnlockFailure(t *testing.T) {
	unlockErr := errors.New("unlock failed")
	conn := &fakeMigrationLockConn{
		execErrs: map[string]error{"SELECT pg_advisory_unlock($1)": unlockErr},
	}

	release, err := acquireMigrationSerializeLock(t.Context(), func(context.Context) (migrationLockConn, error) {
		return conn, nil
	})
	if err != nil {
		t.Fatalf("acquireMigrationSerializeLock() error = %v", err)
	}

	release()

	requireMigrationLockCalls(t, conn.calls, []string{
		"SELECT pg_advisory_lock($1)",
		"SELECT pg_advisory_unlock($1)",
		"close",
	})
}

func requireMigrationLockCalls(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %#v, want %#v", got, want)
	}
}

func requireMigrationLockArg(t *testing.T, args []any) {
	t.Helper()
	if len(args) != 1 {
		t.Fatalf("args = %#v, want advisory lock key", args)
	}
	if args[0] != migrationSerializeLockKey {
		t.Fatalf("advisory lock key = %#v, want %#v", args[0], migrationSerializeLockKey)
	}
}

type fakeMigrationLockConn struct {
	execErrs map[string]error
	calls    []string
	args     [][]any
}

func (c *fakeMigrationLockConn) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	c.calls = append(c.calls, query)
	c.args = append(c.args, append([]any(nil), args...))
	if err := c.execErrs[query]; err != nil {
		return nil, err
	}
	return fakeMigrationLockResult(0), nil
}

func (c *fakeMigrationLockConn) Close() error {
	c.calls = append(c.calls, "close")
	return nil
}

type fakeMigrationLockResult int64

func (fakeMigrationLockResult) LastInsertId() (int64, error) {
	return 0, nil
}

func (fakeMigrationLockResult) RowsAffected() (int64, error) {
	return 0, nil
}
