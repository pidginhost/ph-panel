package adapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// databaseTrackingDriver answers every statement with the database selected on
// the connection it ran on.
type databaseTrackingDriver struct{ ran []string }

type databaseTrackingConn struct {
	d  *databaseTrackingDriver
	db string
}

func (d *databaseTrackingDriver) Connect(context.Context) (driver.Conn, error) {
	return &databaseTrackingConn{d: d}, nil
}
func (d *databaseTrackingDriver) Driver() driver.Driver { return nil }

func (c *databaseTrackingConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not supported")
}
func (c *databaseTrackingConn) Begin() (driver.Tx, error) { return nil, errors.New("not supported") }
func (c *databaseTrackingConn) Close() error              { return nil }

func (c *databaseTrackingConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if db, ok := strings.CutPrefix(q, "USE "); ok {
		c.db = db
	} else {
		c.d.ran = append(c.d.ran, c.db)
	}
	return driver.RowsAffected(1), nil
}

func (c *databaseTrackingConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.d.ran = append(c.d.ran, c.db)
	return &twoColumnRow{}, nil
}

type twoColumnRow struct{ done bool }

func (r *twoColumnRow) Columns() []string { return []string{"a", "b"} }
func (r *twoColumnRow) Close() error      { return nil }
func (r *twoColumnRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0], dest[1] = "x", "y"
	return nil
}

// USE selects a database for one connection only, so the statement after it
// must run on the same one. The pool here keeps no idle connection, which
// hands every separate call a fresh connection.
func TestMySQLStatementsRunInTheSelectedDatabase(t *testing.T) {
	d := &databaseTrackingDriver{}
	db := sql.OpenDB(d)
	db.SetMaxIdleConns(-1)
	t.Cleanup(func() { _ = db.Close() })
	a := &MySQLAdapter{baseAdapter: baseAdapter{db: db}}
	ctx := context.Background()

	_, err := a.ExecuteQuery(ctx, "shop", "DELETE FROM posts")
	require.NoError(t, err)
	_, err = a.ExecuteQuery(ctx, "blog", "SELECT * FROM posts")
	require.NoError(t, err)
	_, err = a.GetTableDDL(ctx, "wiki", "posts")
	require.NoError(t, err)

	assert.Equal(t, []string{"`shop`", "`blog`", "`wiki`"}, d.ran)
	assert.Zero(t, db.Stats().InUse, "connections must go back to the pool")
}
