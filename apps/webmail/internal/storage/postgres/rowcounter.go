package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pgErrUndefinedTable = "42P01"

type rowCounterDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// RowCounter counts table rows through pgx for storage-locality startup
// preflights.
type RowCounter struct {
	db rowCounterDB
}

func NewRowCounter(pool *pgxpool.Pool) *RowCounter {
	return newRowCounter(pool)
}

func newRowCounter(db rowCounterDB) *RowCounter {
	return &RowCounter{db: db}
}

func (c *RowCounter) CountRows(ctx context.Context, table string) (int64, error) {
	if c == nil || c.db == nil {
		return 0, errors.New("postgres: count rows requires a database")
	}
	if table == "" {
		return 0, errors.New("postgres: count rows requires a table")
	}
	var count int64
	err := c.db.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgErrUndefinedTable {
			return 0, nil
		}
		return 0, fmt.Errorf("postgres: count rows in %s: %w", table, err)
	}
	return count, nil
}
