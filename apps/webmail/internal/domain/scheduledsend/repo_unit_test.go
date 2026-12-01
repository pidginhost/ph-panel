package scheduledsend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestRepoCreateEncodesNilCryptoOptionsAsObject(t *testing.T) {
	accountID := uuid.New()
	rowID := uuid.New()
	createdAt := time.Date(2026, 5, 28, 13, 0, 0, 0, time.UTC)
	db := fakeScheduledDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			if !strings.Contains(sql, "crypto_options") {
				t.Fatalf("insert query missing crypto_options:\n%s", sql)
			}
			if got := args[6]; got != "{}" {
				t.Fatalf("crypto_options arg = %#v, want JSON object {}", got)
			}
			return fakeScheduledRow{values: []any{rowID, createdAt}}
		},
	}
	repo := &Repo{db: db}

	got, err := repo.Create(context.Background(), Scheduled{
		EmailAccountID:         accountID,
		IdempotencyKey:         "compose-1",
		MIMEBodyCiphertext:     []byte("mime"),
		RcptEnvelopeCiphertext: []byte("rcpt"),
		SendAfterAt:            createdAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID != rowID {
		t.Fatalf("ID = %s, want %s", got.ID, rowID)
	}
	if got.CryptoOptions == nil || len(got.CryptoOptions) != 0 {
		t.Fatalf("CryptoOptions = %#v, want empty map", got.CryptoOptions)
	}
}

func TestRepoCreateRejectsInvalidScopeBeforeDB(t *testing.T) {
	repo := &Repo{}
	ctx := context.Background()

	if _, err := repo.Create(ctx, Scheduled{}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Create nil account: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.Create(ctx, Scheduled{
		EmailAccountID: uuid.New(),
		Status:         Status("sent-ish"),
	}); !errors.Is(err, ErrInvalidStatus) {
		t.Fatalf("Create invalid status: got %v, want ErrInvalidStatus", err)
	}
	if _, err := repo.List(ctx, uuid.Nil); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("List nil account: got %v, want ErrInvalidAccountID", err)
	}
}

func TestClaimSQLHonorsRetryBackoff(t *testing.T) {
	now := time.Date(2026, 5, 28, 14, 0, 0, 0, time.UTC)
	db := fakeScheduledDB{
		query: func(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
			for _, want := range []string{
				"last_attempt_at +",
				"POWER(",
				"FOR UPDATE SKIP LOCKED",
				"locked_at < $1 -",
			} {
				if !strings.Contains(sql, want) {
					t.Fatalf("claim query missing %q:\n%s", want, sql)
				}
			}
			if got, want := args[0], now; got != want {
				t.Fatalf("now arg = %v, want %v", got, want)
			}
			if got, want := args[1], 2; got != want {
				t.Fatalf("limit arg = %v, want %v", got, want)
			}
			if got, want := args[2], MaxStaleLock.Seconds(); got != want {
				t.Fatalf("stale-lock seconds = %v, want %v", got, want)
			}
			if got, want := args[3], retryCapSeconds(); got != want {
				t.Fatalf("retry cap seconds = %v, want %v", got, want)
			}
			if got, want := args[4], retryBaseSeconds(); got != want {
				t.Fatalf("retry base seconds = %v, want %v", got, want)
			}
			return emptyScheduledRows{}, nil
		},
	}
	repo := &Repo{db: db}

	rows, err := repo.Claim(context.Background(), now, 2)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("Claim rows = %d, want 0", len(rows))
	}
}

func TestCancelUsesTransactionAndStatusScopedUpdate(t *testing.T) {
	accountID := uuid.New()
	rowID := uuid.New()
	tx := &fakeScheduledTx{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			if !strings.Contains(sql, "FOR UPDATE") {
				t.Fatalf("cancel lock query missing FOR UPDATE:\n%s", sql)
			}
			if args[0] != accountID || args[1] != rowID {
				t.Fatalf("cancel lock args = %#v, want account/id", args)
			}
			return fakeScheduledRow{values: []any{"scheduled"}}
		},
		exec: func(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if !strings.Contains(sql, "AND status = 'scheduled'") {
				t.Fatalf("cancel update is not status-scoped:\n%s", sql)
			}
			if args[0] != accountID || args[1] != rowID {
				t.Fatalf("cancel update args = %#v, want account/id", args)
			}
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}
	repo := &Repo{
		db: fakeScheduledDB{},
		begin: func(context.Context) (scheduledTx, error) {
			return tx, nil
		},
	}

	if err := repo.Cancel(context.Background(), accountID, rowID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if !tx.committed {
		t.Fatal("Cancel did not commit the transaction")
	}
	if tx.rolledBack {
		t.Fatal("Cancel rolled back after a successful commit")
	}
}

func TestHasDueDoesNotClaimOrReleaseRows(t *testing.T) {
	db := fakeScheduledDB{
		queryRow: func(_ context.Context, sql string, _ ...any) pgx.Row {
			if !strings.Contains(sql, "SELECT EXISTS") {
				t.Fatalf("HasDue query is not a read-only exists check:\n%s", sql)
			}
			if strings.Contains(sql, "UPDATE webmail_scheduled_send") {
				t.Fatalf("HasDue must not mutate rows:\n%s", sql)
			}
			return fakeScheduledRow{values: []any{true}}
		},
		query: func(context.Context, string, ...any) (pgx.Rows, error) {
			t.Fatal("HasDue unexpectedly called Query/Claim")
			return nil, nil
		},
		exec: func(context.Context, string, ...any) (pgconn.CommandTag, error) {
			t.Fatal("HasDue unexpectedly called Exec/release")
			return pgconn.CommandTag{}, nil
		},
	}
	repo := &Repo{db: db}

	ok, err := HasDue(context.Background(), repo, time.Date(2026, 5, 28, 15, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("HasDue: %v", err)
	}
	if !ok {
		t.Fatal("HasDue = false, want true")
	}
}

func TestIdempotentScheduleReturnsExistingIDOnDuplicate(t *testing.T) {
	accountID := uuid.New()
	existingID := uuid.New()
	var calls int
	db := fakeScheduledDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			calls++
			switch calls {
			case 1:
				if !strings.Contains(sql, "INSERT INTO webmail_scheduled_send") {
					t.Fatalf("first query = %s, want insert", sql)
				}
				return fakeScheduledRow{err: &pgconn.PgError{Code: "23505"}}
			case 2:
				if !strings.Contains(sql, "idempotency_key = $2") {
					t.Fatalf("second query must fetch existing id by idempotency key:\n%s", sql)
				}
				if args[0] != accountID || args[1] != "compose-1" {
					t.Fatalf("existing-id args = %#v, want account/key", args)
				}
				return fakeScheduledRow{values: []any{existingID}}
			default:
				t.Fatalf("unexpected query call %d: %s", calls, sql)
				return fakeScheduledRow{err: errors.New("unexpected query")}
			}
		},
	}
	repo := &Repo{db: db}

	got, err := IdempotentSchedule(context.Background(), repo, Scheduled{
		EmailAccountID:         accountID,
		IdempotencyKey:         "compose-1",
		MIMEBodyCiphertext:     []byte("mime"),
		RcptEnvelopeCiphertext: []byte("rcpt"),
		SendAfterAt:            time.Date(2026, 5, 28, 16, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("IdempotentSchedule: %v", err)
	}
	if got != existingID {
		t.Fatalf("ID = %s, want existing %s", got, existingID)
	}
}

func TestMarkDispatchedRequiresCurrentDispatchClaim(t *testing.T) {
	rowID := uuid.New()
	lockedAt := time.Date(2026, 5, 28, 17, 0, 0, 0, time.UTC)
	db := fakeScheduledDB{
		exec: func(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if !strings.Contains(sql, "status = 'dispatching'") || !strings.Contains(sql, "locked_at = $3") {
				t.Fatalf("mark dispatched query is not fenced by the claim:\n%s", sql)
			}
			if args[0] != rowID || args[2] != lockedAt {
				t.Fatalf("mark dispatched args = %#v, want id/locked_at", args)
			}
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}
	repo := &Repo{db: db}

	if err := repo.MarkDispatched(context.Background(), Scheduled{
		ID:       rowID,
		Status:   StatusDispatching,
		LockedAt: &lockedAt,
	}, lockedAt.Add(time.Minute)); err != nil {
		t.Fatalf("MarkDispatched: %v", err)
	}
	if err := repo.MarkDispatched(context.Background(), Scheduled{
		ID:     rowID,
		Status: StatusScheduled,
	}, lockedAt.Add(time.Minute)); !errors.Is(err, ErrStaleClaim) {
		t.Fatalf("MarkDispatched without claim: got %v, want ErrStaleClaim", err)
	}
}

func TestBackoffFor(t *testing.T) {
	tests := []struct {
		attempts int
		want     time.Duration
	}{
		{attempts: 0, want: 30 * time.Second},
		{attempts: 1, want: 30 * time.Second},
		{attempts: 2, want: time.Minute},
		{attempts: 7, want: 30 * time.Minute},
		{attempts: 20, want: 30 * time.Minute},
	}
	for _, tt := range tests {
		if got := BackoffFor(tt.attempts); got != tt.want {
			t.Fatalf("BackoffFor(%d) = %s, want %s", tt.attempts, got, tt.want)
		}
	}
}

func TestNewWorkerRejectsDeliveryTimeoutBeyondStaleLock(t *testing.T) {
	_, err := NewWorker(Config{
		Repo:            &Repo{},
		Sender:          fakeSender{},
		DeliveryTimeout: MaxStaleLock,
	})
	if err == nil || !strings.Contains(err.Error(), "delivery timeout") {
		t.Fatalf("NewWorker error = %v, want delivery timeout validation", err)
	}
}

type fakeSender struct{}

func (fakeSender) Deliver(context.Context, Scheduled) error { return nil }

type fakeScheduledDB struct {
	queryRow func(ctx context.Context, sql string, args ...any) pgx.Row
	query    func(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	exec     func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (f fakeScheduledDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.queryRow == nil {
		panic("unexpected QueryRow")
	}
	return f.queryRow(ctx, sql, args...)
}

func (f fakeScheduledDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if f.query == nil {
		panic("unexpected Query")
	}
	return f.query(ctx, sql, args...)
}

func (f fakeScheduledDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if f.exec == nil {
		panic("unexpected Exec")
	}
	return f.exec(ctx, sql, args...)
}

type fakeScheduledTx struct {
	queryRow   func(ctx context.Context, sql string, args ...any) pgx.Row
	exec       func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	committed  bool
	rolledBack bool
}

func (f *fakeScheduledTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.queryRow == nil {
		panic("unexpected tx QueryRow")
	}
	return f.queryRow(ctx, sql, args...)
}

func (f *fakeScheduledTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if f.exec == nil {
		panic("unexpected tx Exec")
	}
	return f.exec(ctx, sql, args...)
}

func (f *fakeScheduledTx) Commit(context.Context) error {
	f.committed = true
	return nil
}

func (f *fakeScheduledTx) Rollback(context.Context) error {
	f.rolledBack = true
	return nil
}

type fakeScheduledRow struct {
	values []any
	err    error
}

func (r fakeScheduledRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination count got %d, want %d", len(dest), len(r.values))
	}
	for i, value := range r.values {
		switch d := dest[i].(type) {
		case *bool:
			v, ok := value.(bool)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want bool", i, value)
			}
			*d = v
		case *string:
			v, ok := value.(string)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want string", i, value)
			}
			*d = v
		case *uuid.UUID:
			v, ok := value.(uuid.UUID)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want uuid.UUID", i, value)
			}
			*d = v
		case *time.Time:
			v, ok := value.(time.Time)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want time.Time", i, value)
			}
			*d = v
		default:
			return fmt.Errorf("scan column %d: unsupported destination %T", i, d)
		}
	}
	return nil
}

type emptyScheduledRows struct{}

func (emptyScheduledRows) Close()                                       {}
func (emptyScheduledRows) Err() error                                   { return nil }
func (emptyScheduledRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (emptyScheduledRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (emptyScheduledRows) Next() bool                                   { return false }
func (emptyScheduledRows) Scan(...any) error                            { return errors.New("unexpected Scan") }
func (emptyScheduledRows) Values() ([]any, error)                       { return nil, nil }
func (emptyScheduledRows) RawValues() [][]byte                          { return nil }
func (emptyScheduledRows) Conn() *pgx.Conn                              { return nil }
func (emptyScheduledRows) TypeMap() *pgtype.Map                         { return nil }
