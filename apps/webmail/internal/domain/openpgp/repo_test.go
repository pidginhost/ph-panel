package openpgp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRingDeleteSoftDeletesTrustRingEntry(t *testing.T) {
	var capturedSQL string
	db := &captureDB{
		execFunc: func(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
			capturedSQL = sql
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}
	repo := &Repo{db: db}

	if err := repo.RingDelete(context.Background(), uuid.New(), uuid.New()); err != nil {
		t.Fatalf("RingDelete: %v", err)
	}
	if !strings.Contains(capturedSQL, "UPDATE webmail_user_openpgp_pubkey_ring") {
		t.Fatalf("RingDelete should update the ring row, sql: %s", capturedSQL)
	}
	if !strings.Contains(capturedSQL, "SET revoked_at = COALESCE(revoked_at, now())") {
		t.Fatalf("RingDelete should preserve history by stamping revoked_at, sql: %s", capturedSQL)
	}
	if strings.Contains(capturedSQL, "DELETE FROM webmail_user_openpgp_pubkey_ring") {
		t.Fatalf("RingDelete hard-deleted the ring row: %s", capturedSQL)
	}
}

type captureDB struct {
	queryRowFunc func(context.Context, string, ...any) scanRow
	queryFunc    func(context.Context, string, ...any) (pgx.Rows, error)
	execFunc     func(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (db *captureDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if db.queryRowFunc == nil {
		panic("unexpected QueryRow")
	}
	return db.queryRowFunc(ctx, sql, args...)
}

func (db *captureDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if db.queryFunc == nil {
		panic("unexpected Query")
	}
	return db.queryFunc(ctx, sql, args...)
}

func (db *captureDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if db.execFunc == nil {
		panic("unexpected Exec")
	}
	return db.execFunc(ctx, sql, args...)
}

type failDB struct {
	t *testing.T
}

func (db failDB) QueryRow(context.Context, string, ...any) pgx.Row {
	db.t.Fatal("repo QueryRow should not be called")
	return scanRow{}
}

func (db failDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	db.t.Fatal("repo Query should not be called")
	return nil, nil
}

func (db failDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.t.Fatal("repo Exec should not be called")
	return pgconn.CommandTag{}, nil
}

type scanRow struct {
	values []any
}

func (r scanRow) Scan(dest ...any) error {
	for i, value := range r.values {
		switch d := dest[i].(type) {
		case *uuid.UUID:
			*d = value.(uuid.UUID)
		case *string:
			*d = value.(string)
		case *[]byte:
			*d = value.([]byte)
		case *time.Time:
			*d = value.(time.Time)
		default:
			panic("unexpected scan destination")
		}
	}
	return nil
}
