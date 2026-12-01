package receipts

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestRepoRequestCreateStoresEmptyRecipientListAsArray(t *testing.T) {
	accountID := uuid.New()
	requestID := uuid.New()
	createdAt := time.Date(2026, 5, 28, 13, 0, 0, 0, time.UTC)
	db := fakeReceiptsDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			require.Contains(t, sql, "INSERT INTO webmail_receipt_request")
			require.Len(t, args, 7)
			require.Equal(t, "[]", args[4])
			return fakeReceiptsRow{values: []any{
				requestID,
				accountID,
				nil,
				"orig-1@example.com",
				[]byte(`[]`),
				createdAt,
				createdAt,
			}}
		},
	}
	repo := &Repo{db: db}

	got, err := repo.RequestCreate(context.Background(), ReceiptRequest{
		ID:                   requestID,
		EmailAccountID:       accountID,
		OriginatingMessageID: "orig-1@example.com",
		CreatedAt:            createdAt,
	})
	require.NoError(t, err)
	require.Empty(t, got.RequestedTo)
	require.Equal(t, requestID, got.ID)
	require.Equal(t, accountID, got.EmailAccountID)
}

func TestRepoRequestCreateDuplicateReturnsPersistedRow(t *testing.T) {
	accountID := uuid.New()
	attemptID := uuid.New()
	existingID := uuid.New()
	identityID := uuid.New()
	attemptedAt := time.Date(2026, 5, 28, 14, 0, 0, 0, time.UTC)
	persistedSentAt := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	persistedCreatedAt := time.Date(2026, 5, 28, 12, 1, 0, 0, time.UTC)
	calls := 0
	db := fakeReceiptsDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			calls++
			switch calls {
			case 1:
				require.Contains(t, sql, "INSERT INTO webmail_receipt_request")
				return fakeReceiptsRow{err: pgx.ErrNoRows}
			case 2:
				require.Contains(t, sql, "requested_to")
				require.Contains(t, sql, "sent_at")
				require.Len(t, args, 2)
				require.Equal(t, accountID, args[0])
				require.Equal(t, "orig-duplicate@example.com", args[1])
				return fakeReceiptsRow{values: []any{
					existingID,
					accountID,
					identityID,
					"orig-duplicate@example.com",
					[]byte(`["persisted@example.com"]`),
					persistedSentAt,
					persistedCreatedAt,
				}}
			default:
				t.Fatalf("unexpected QueryRow call %d", calls)
				return fakeReceiptsRow{}
			}
		},
	}
	repo := &Repo{db: db}

	got, err := repo.RequestCreate(context.Background(), ReceiptRequest{
		ID:                   attemptID,
		EmailAccountID:       accountID,
		OriginatingMessageID: "orig-duplicate@example.com",
		RequestedTo:          []string{"attempted@example.com"},
		SentAt:               attemptedAt,
		CreatedAt:            attemptedAt,
	})
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, existingID, got.ID)
	require.Equal(t, &identityID, got.IdentityID)
	require.Equal(t, []string{"persisted@example.com"}, got.RequestedTo)
	require.True(t, got.SentAt.Equal(persistedSentAt))
	require.True(t, got.CreatedAt.Equal(persistedCreatedAt))
}

func TestRepoReceiptCreateReturnsPersistedRowOnReportingIDConflict(t *testing.T) {
	accountID := uuid.New()
	inputID := uuid.New()
	existingID := uuid.New()
	receivedAt := time.Date(2026, 5, 28, 15, 0, 0, 0, time.UTC)
	db := fakeReceiptsDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			require.Contains(t, sql, "INSERT INTO webmail_message_receipt")
			require.Contains(t, sql, "RETURNING id, email_account_id, originating_message_id")
			require.Len(t, args, 9)
			require.Equal(t, "report-1@example.com", args[3])
			return fakeReceiptsRow{values: []any{
				existingID,
				accountID,
				"persisted-origin@example.com",
				"report-1@example.com",
				"Original Reporter <reporter@example.com>",
				"alice@example.com",
				string(StatusDisplayed),
				false,
				receivedAt,
			}}
		},
	}
	repo := &Repo{db: db}

	got, err := repo.ReceiptCreate(context.Background(), MessageReceipt{
		ID:                   inputID,
		EmailAccountID:       accountID,
		OriginatingMessageID: "attempted-origin@example.com",
		ReportingMessageID:   "<report-1@example.com>",
		ReportingFrom:        "Forged Reporter <forged@example.com>",
		FinalRecipient:       "bob@example.com",
		ReceiptStatus:        StatusFailed,
		Matched:              true,
	})
	require.NoError(t, err)
	require.Equal(t, existingID, got.ID)
	require.Equal(t, "persisted-origin@example.com", got.OriginatingMessageID)
	require.Equal(t, "Original Reporter <reporter@example.com>", got.ReportingFrom)
	require.Equal(t, StatusDisplayed, got.ReceiptStatus)
	require.False(t, got.Matched)
	require.True(t, got.ReceivedAt.Equal(receivedAt))
}

func TestRepoRejectsInvalidValuesBeforeDB(t *testing.T) {
	repo := NewRepo(nil)

	_, err := repo.RequestCreate(context.Background(), ReceiptRequest{})
	require.ErrorIs(t, err, ErrInvalidAccountID)

	_, err = repo.RequestCreate(context.Background(), ReceiptRequest{EmailAccountID: uuid.New()})
	require.ErrorIs(t, err, ErrMissingOriginatingID)

	_, _, err = repo.LookupRequest(context.Background(), uuid.Nil, "orig@example.com")
	require.ErrorIs(t, err, ErrInvalidAccountID)

	_, _, err = repo.LookupRequest(context.Background(), uuid.New(), "")
	require.ErrorIs(t, err, ErrMissingOriginatingID)

	_, err = repo.ReceiptCreate(context.Background(), MessageReceipt{EmailAccountID: uuid.New()})
	require.ErrorIs(t, err, ErrMissingOriginatingID)

	_, err = repo.ReceiptCreate(context.Background(), MessageReceipt{
		EmailAccountID:       uuid.New(),
		OriginatingMessageID: "orig@example.com",
		ReceiptStatus:        Status("bogus"),
	})
	require.ErrorIs(t, err, ErrInvalidStatus)

	_, err = repo.ListReceipts(context.Background(), uuid.Nil)
	require.ErrorIs(t, err, ErrInvalidAccountID)
}

type fakeReceiptsDB struct {
	queryRow func(ctx context.Context, sql string, args ...any) pgx.Row
	query    func(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (f fakeReceiptsDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.queryRow == nil {
		panic("unexpected QueryRow")
	}
	return f.queryRow(ctx, sql, args...)
}

func (f fakeReceiptsDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if f.query == nil {
		panic("unexpected Query")
	}
	return f.query(ctx, sql, args...)
}

func (fakeReceiptsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("unexpected Exec")
}

type fakeReceiptsRow struct {
	values []any
	err    error
}

func (r fakeReceiptsRow) Scan(dest ...any) error {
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
		case **uuid.UUID:
			if value == nil {
				*d = nil
				continue
			}
			switch v := value.(type) {
			case uuid.UUID:
				copied := v
				*d = &copied
			case *uuid.UUID:
				*d = v
			default:
				return fmt.Errorf("scan column %d: got %T, want uuid.UUID or *uuid.UUID", i, value)
			}
		case *[]byte:
			v, ok := value.([]byte)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want []byte", i, value)
			}
			*d = append((*d)[:0], v...)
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
