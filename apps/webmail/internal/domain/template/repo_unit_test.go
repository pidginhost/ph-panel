package template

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
)

func TestRepoRejectsInvalidScopeBeforeDB(t *testing.T) {
	repo := NewRepo(nil)
	ctx := context.Background()
	accountID := uuid.New()
	templateID := uuid.New()
	validTemplate := Template{
		ID:             templateID,
		EmailAccountID: accountID,
		Name:           "Welcome",
	}

	if _, err := repo.Create(ctx, Template{Name: "Welcome"}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Create nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.Update(ctx, Template{ID: templateID, Name: "Welcome"}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Update nil account id: got %v, want ErrInvalidAccountID", err)
	}
	missingID := validTemplate
	missingID.ID = uuid.Nil
	if _, err := repo.Update(ctx, missingID); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Update nil template id: got %v, want ErrInvalidTemplateID", err)
	}
	if _, err := repo.List(ctx, uuid.Nil); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("List nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.Get(ctx, uuid.Nil, templateID); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Get nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.Get(ctx, accountID, uuid.Nil); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Get nil template id: got %v, want ErrInvalidTemplateID", err)
	}
	if err := repo.Delete(ctx, uuid.Nil, templateID); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Delete nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.Delete(ctx, accountID, uuid.Nil); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Delete nil template id: got %v, want ErrInvalidTemplateID", err)
	}
}

func TestRepoUpdateReturnsPersistedTemplate(t *testing.T) {
	accountID := uuid.New()
	templateID := uuid.New()
	createdAt := time.Date(2026, 5, 28, 10, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 5, 28, 10, 5, 0, 0, time.UTC)
	db := fakeTemplateDB{
		queryRow: func(_ context.Context, sql string, args ...any) pgx.Row {
			if !strings.Contains(sql, "RETURNING id, email_account_id, name, subject, body_text") {
				t.Fatalf("update must return the full persisted template row, query was:\n%s", sql)
			}
			if len(args) != 8 {
				t.Fatalf("update args length got %d, want 8", len(args))
			}
			if args[0] != accountID || args[1] != templateID {
				t.Fatalf("update scope args got %v/%v, want %v/%v", args[0], args[1], accountID, templateID)
			}
			return fakeTemplateRow{values: []any{
				templateID,
				accountID,
				"Saved",
				"Subject",
				"Plain body",
				"<p>HTML body</p>",
				[]byte(`["` + validHash + `"]`),
				createdAt,
				updatedAt,
			}}
		},
	}
	repo := newRepoWithDB(db)

	got, err := repo.Update(context.Background(), Template{
		ID:               templateID,
		EmailAccountID:   accountID,
		Name:             "Saved",
		Subject:          "Subject",
		BodyText:         "Plain body",
		BodyHTML:         "<p>HTML body</p>",
		AttachmentHashes: []string{validHash},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.ID != templateID || got.EmailAccountID != accountID {
		t.Fatalf("returned wrong scope: %+v", got)
	}
	if !got.CreatedAt.Equal(createdAt) {
		t.Fatalf("CreatedAt got %v, want %v", got.CreatedAt, createdAt)
	}
	if !got.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("UpdatedAt got %v, want %v", got.UpdatedAt, updatedAt)
	}
	if got.BodyHTML != "<p>HTML body</p>" {
		t.Fatalf("BodyHTML got %q", got.BodyHTML)
	}
	if len(got.AttachmentHashes) != 1 || got.AttachmentHashes[0] != validHash {
		t.Fatalf("AttachmentHashes got %#v", got.AttachmentHashes)
	}
}

func TestMarshalHashesDoesNotNormalizeInvalidInput(t *testing.T) {
	got, err := marshalHashes([]string{" ABC "})
	if err != nil {
		t.Fatalf("marshalHashes: %v", err)
	}
	if got != `[" ABC "]` {
		t.Fatalf("marshalHashes normalized invalid input: got %q", got)
	}
}

type fakeTemplateDB struct {
	queryRow func(ctx context.Context, sql string, args ...any) pgx.Row
}

func (f fakeTemplateDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.queryRow == nil {
		panic("unexpected QueryRow")
	}
	return f.queryRow(ctx, sql, args...)
}

func (fakeTemplateDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	panic("unexpected Query")
}

func (fakeTemplateDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("unexpected Exec")
}

type fakeTemplateRow struct {
	values []any
	err    error
}

func (r fakeTemplateRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination count got %d, want %d", len(dest), len(r.values))
	}
	for i, value := range r.values {
		switch d := dest[i].(type) {
		case *uuid.UUID:
			v, ok := value.(uuid.UUID)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want uuid.UUID", i, value)
			}
			*d = v
		case *string:
			v, ok := value.(string)
			if !ok {
				return fmt.Errorf("scan column %d: got %T, want string", i, value)
			}
			*d = v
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
