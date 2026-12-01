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

func TestPostgresGetTableDataReturnsPrimaryKeyLookupError(t *testing.T) {
	db := sql.OpenDB(postgresTestConnector{pkErr: errors.New("pk lookup failed")})
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	a := postgresAdapterForTest(db)

	_, err := a.GetTableData(context.Background(), "test", "users", TableDataOptions{})

	require.Error(t, err)
	assert.ErrorContains(t, err, "get pk columns")
	assert.ErrorContains(t, err, "pk lookup failed")
}

func TestPostgresGetTableDataReturnsRowCountError(t *testing.T) {
	db := sql.OpenDB(postgresTestConnector{countErr: errors.New("count failed")})
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	a := postgresAdapterForTest(db)

	_, err := a.GetTableData(context.Background(), "test", "users", TableDataOptions{})

	require.Error(t, err)
	assert.ErrorContains(t, err, "count rows")
	assert.ErrorContains(t, err, "count failed")
}

func postgresAdapterForTest(db *sql.DB) *PostgresAdapter {
	return &PostgresAdapter{
		baseAdapter: baseAdapter{db: db},
		cfg:         PostgresConfig{Database: "test"},
		conns:       map[string]*sql.DB{"test": db},
	}
}

type postgresTestConnector struct {
	pkErr    error
	countErr error
}

func (c postgresTestConnector) Connect(context.Context) (driver.Conn, error) {
	return postgresTestConn(c), nil
}

func (c postgresTestConnector) Driver() driver.Driver { return postgresTestDriver{} }

type postgresTestDriver struct{}

func (postgresTestDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("postgres test driver must be opened through its connector")
}

type postgresTestConn postgresTestConnector

func (postgresTestConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (postgresTestConn) Close() error                        { return nil }
func (postgresTestConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c postgresTestConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "FROM pg_index"):
		if c.pkErr != nil {
			return nil, c.pkErr
		}
		return &postgresTestRows{columns: []string{"attname"}, values: [][]driver.Value{{"id"}}}, nil
	case strings.Contains(query, "SELECT COUNT(*)"):
		if c.countErr != nil {
			return nil, c.countErr
		}
		return &postgresTestRows{columns: []string{"count"}, values: [][]driver.Value{{int64(1)}}}, nil
	default:
		return nil, errors.New("unexpected query")
	}
}

type postgresTestRows struct {
	columns []string
	values  [][]driver.Value
	index   int
}

func (r *postgresTestRows) Columns() []string { return r.columns }
func (r *postgresTestRows) Close() error      { return nil }

func (r *postgresTestRows) Next(dest []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.index])
	r.index++
	return nil
}
