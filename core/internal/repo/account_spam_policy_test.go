package repo_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var registerAccountSpamPolicyDriver sync.Once

func TestAccountRepoUpdateSpamPolicyReportsMissingAccount(t *testing.T) {
	db := openAccountSpamPolicyDB(t, 0)
	defer db.Close() //nolint:errcheck

	err := repo.NewAccountRepo(db).UpdateSpamPolicy(
		t.Context(), uuid.New(), "standard", "[SPAM]", nil, nil, 0,
	)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("UpdateSpamPolicy error = %v, want sql.ErrNoRows", err)
	}
}

func TestAccountRepoUpdateSpamPolicyAcceptsUpdatedAccount(t *testing.T) {
	db := openAccountSpamPolicyDB(t, 1)
	defer db.Close() //nolint:errcheck

	err := repo.NewAccountRepo(db).UpdateSpamPolicy(
		t.Context(), uuid.New(), "strict", "[JUNK]",
		[]string{"trusted@example.com"}, []string{"blocked@example.com"}, 8.5,
	)
	if err != nil {
		t.Fatalf("UpdateSpamPolicy: %v", err)
	}
}

func openAccountSpamPolicyDB(t *testing.T, rowsAffected int64) *sql.DB {
	t.Helper()
	registerAccountSpamPolicyDriver.Do(func() {
		sql.Register("account_spam_policy_test", accountSpamPolicyDriver{})
	})
	db, err := sql.Open("account_spam_policy_test", strconv.FormatInt(rowsAffected, 10))
	if err != nil {
		t.Fatalf("open account spam policy test db: %v", err)
	}
	return db
}

type accountSpamPolicyDriver struct{}

func (accountSpamPolicyDriver) Open(name string) (driver.Conn, error) {
	rowsAffected, err := strconv.ParseInt(name, 10, 64)
	if err != nil {
		return nil, err
	}
	return accountSpamPolicyConn{rowsAffected: rowsAffected}, nil
}

type accountSpamPolicyConn struct {
	rowsAffected int64
}

func (accountSpamPolicyConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not implemented")
}

func (accountSpamPolicyConn) Close() error {
	return nil
}

func (accountSpamPolicyConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not implemented")
}

func (c accountSpamPolicyConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(c.rowsAffected), nil
}
