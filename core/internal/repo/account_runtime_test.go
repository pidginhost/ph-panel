package repo_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountRepoUpdateRuntimeReturnsCommittedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	deletedID, cleanupDeleted := seedDomainRepoAccount(t, db)
	defer cleanupDeleted()
	_, err := db.ExecContext(t.Context(), `UPDATE accounts SET status='deleted' WHERE id=$1`, deletedID)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `UPDATE accounts SET
		override_redis_max_memory_mb=64, spam_filter_mode='strict', spam_subject_prefix='[JUNK]',
		spam_allowlist=ARRAY['trusted@example.com'], spam_blocklist=ARRAY['blocked@example.com'],
		spam_score_threshold=8.5, php_ini_overrides='{"memory_limit":"128M"}',
		memory_used_mb=23, memory_limit_mb=128, redis_used_mb=17,
		status='suspended', suspension_reason='bandwidth', updated_at=NOW()-INTERVAL '1 day'
		WHERE id=$1`, accountID)
	require.NoError(t, err)
	accounts := repo.NewAccountRepo(db)
	before, err := accounts.FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, before)

	updated, err := accounts.UpdateRuntimeForAccounts(t.Context(), []uuid.UUID{accountID, deletedID, uuid.New()}, "php", "8.4")
	require.NoError(t, err)
	require.Len(t, updated, 1)
	stored, err := accounts.FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, *stored, updated[0])
	assert.Equal(t, "php", updated[0].RuntimeName)
	assert.Equal(t, "8.4", updated[0].RuntimeVersion)
	assert.True(t, updated[0].UpdatedAt.After(before.UpdatedAt))
	before.RuntimeName = updated[0].RuntimeName
	before.RuntimeVersion = updated[0].RuntimeVersion
	before.UpdatedAt = updated[0].UpdatedAt
	assert.Equal(t, *before, updated[0], "runtime migration must preserve the rest of the account")

	updated, err = accounts.UpdateRuntimeForAccounts(t.Context(), nil, "php", "8.4")
	require.NoError(t, err)
	assert.Empty(t, updated)
	updated, err = accounts.UpdateRuntimeForAccounts(t.Context(), []uuid.UUID{deletedID, uuid.New()}, "php", "8.4")
	require.NoError(t, err)
	assert.Empty(t, updated)
}

func TestAccountRepoUpdateRuntimeDiscardsFailedBatch(t *testing.T) {
	for _, tc := range []struct {
		stage string
		error string
	}{
		{"query", "query failed"},
		{"scan", "scan updated account runtime"},
		{"iterate", "result stream failed"},
		{"commit", "commit failed"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			conn := &runtimeFailureConn{stage: tc.stage}
			db := sql.OpenDB(runtimeFailureConnector{conn: conn})
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			updated, err := repo.NewAccountRepo(db).UpdateRuntimeForAccounts(t.Context(), []uuid.UUID{uuid.New()}, "php", "8.4")
			require.ErrorContains(t, err, tc.error)
			assert.Empty(t, updated, "failed batches must not supply event payloads")
			assert.True(t, conn.began)
			if tc.stage == "commit" {
				assert.True(t, conn.commitAttempted)
			} else {
				assert.False(t, conn.commitAttempted, "incomplete event payloads must roll back the update")
				assert.True(t, conn.rolledBack)
			}
		})
	}
}

type runtimeFailureConnector struct{ conn *runtimeFailureConn }

func (c runtimeFailureConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c runtimeFailureConnector) Driver() driver.Driver                        { return c }
func (c runtimeFailureConnector) Open(string) (driver.Conn, error)             { return c.conn, nil }

type runtimeFailureConn struct {
	stage           string
	began           bool
	commitAttempted bool
	rolledBack      bool
}

func (c *runtimeFailureConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c *runtimeFailureConn) Close() error { return nil }
func (c *runtimeFailureConn) Begin() (driver.Tx, error) {
	c.began = true
	return c, nil
}
func (c *runtimeFailureConn) Commit() error {
	c.commitAttempted = true
	return errors.New("commit failed")
}
func (c *runtimeFailureConn) Rollback() error {
	c.rolledBack = true
	return nil
}
func (c *runtimeFailureConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.stage == "query" {
		return nil, errors.New("query failed")
	}
	now := time.Now().UTC()
	values := []driver.Value{
		uuid.NewString(), uuid.NewString(), uuid.NewString(), nil, nil,
		"runtime.example.com", "/home/runtime", "active", "hosting", false, "", int64(0), int64(0),
		float64(0), int64(0), int64(0), int64(0), int64(0),
		nil, nil, nil, nil, nil, nil, nil, int64(0),
		"php", "8.4", []byte(`{}`), "strict", "[JUNK]", "{}", "{}", float64(0), nil, now, now,
	}
	if c.stage == "scan" {
		values[0] = "invalid account id"
	}
	return &runtimeFailureRows{stage: c.stage, values: values}, nil
}

type runtimeFailureRows struct {
	stage  string
	values []driver.Value
	sent   bool
}

func (r *runtimeFailureRows) Columns() []string { return make([]string, len(r.values)) }
func (r *runtimeFailureRows) Close() error      { return nil }
func (r *runtimeFailureRows) Next(dest []driver.Value) error {
	if !r.sent {
		r.sent = true
		copy(dest, r.values)
		return nil
	}
	if r.stage == "iterate" {
		return errors.New("result stream failed")
	}
	return io.EOF
}
