package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeCountDB struct {
	query string
	args  []any
	row   pgx.Row
}

func (f *fakeCountDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.query = sql
	f.args = args
	return f.row
}

type fakeCountRow struct {
	count int64
	err   error
}

func (f fakeCountRow) Scan(dest ...any) error {
	if f.err != nil {
		return f.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("dest len=%d", len(dest))
	}
	out, ok := dest[0].(*int64)
	if !ok {
		return fmt.Errorf("dest type=%T", dest[0])
	}
	*out = f.count
	return nil
}

func TestRowCounterCountsQuotedTable(t *testing.T) {
	db := &fakeCountDB{row: fakeCountRow{count: 7}}
	counter := newRowCounter(db)

	got, err := counter.CountRows(context.Background(), "webmail_contact")
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if got != 7 {
		t.Fatalf("count=%d want 7", got)
	}
	if db.query != `SELECT count(*) FROM "webmail_contact"` {
		t.Fatalf("query=%q", db.query)
	}
	if len(db.args) != 0 {
		t.Fatalf("args=%v want none", db.args)
	}
}

func TestRowCounterMissingTableReturnsZero(t *testing.T) {
	db := &fakeCountDB{row: fakeCountRow{err: &pgconn.PgError{Code: pgErrUndefinedTable}}}
	counter := newRowCounter(db)

	got, err := counter.CountRows(context.Background(), "webmail_future_table")
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if got != 0 {
		t.Fatalf("count=%d want 0", got)
	}
}

func TestRowCounterWrapsScanErrors(t *testing.T) {
	sentinel := errors.New("connection refused")
	db := &fakeCountDB{row: fakeCountRow{err: sentinel}}
	counter := newRowCounter(db)

	_, err := counter.CountRows(context.Background(), "webmail_contact")
	if !errors.Is(err, sentinel) {
		t.Fatalf("error=%v want sentinel", err)
	}
}
