package pushsub

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestRepo_RejectsNilAccountID guards the boundary check on every
// tenant-scoped method on Repo. The repo is built against a nil pool;
// validation must short-circuit before any SQL is dispatched.
func TestRepo_RejectsNilAccountID(t *testing.T) {
	repo := NewRepo(nil)
	ctx := context.Background()
	rec := Record{ID: uuid.New(), Endpoint: "https://push.example/x"}

	if _, err := repo.Upsert(ctx, Record{Endpoint: "https://push.example/x"}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("upsert: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.Delete(ctx, uuid.Nil, "https://push.example/x"); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("delete: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.ListLive(ctx, uuid.Nil); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("list live: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.MarkFailed(ctx, rec, time.Now()); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("mark failed: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.TouchSeen(ctx, rec, time.Now()); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("touch seen: got %v, want ErrInvalidAccountID", err)
	}
}

func TestRepo_RejectsEmptyEndpoint(t *testing.T) {
	repo := NewRepo(nil)
	ctx := context.Background()
	acc := uuid.New()
	rec := Record{ID: uuid.New(), EmailAccountID: acc}

	if _, err := repo.Upsert(ctx, Record{EmailAccountID: acc, Endpoint: ""}); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("upsert: got %v, want ErrInvalidEndpoint", err)
	}
	if err := repo.Delete(ctx, acc, ""); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("delete: got %v, want ErrInvalidEndpoint", err)
	}
	if err := repo.MarkFailed(ctx, rec, time.Now()); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("mark failed: got %v, want ErrInvalidEndpoint", err)
	}
	if err := repo.TouchSeen(ctx, rec, time.Now()); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("touch seen: got %v, want ErrInvalidEndpoint", err)
	}
}

func TestRepo_RejectsNilIDOnFailureSeenUpdates(t *testing.T) {
	repo := NewRepo(nil)
	ctx := context.Background()

	if err := repo.MarkFailed(ctx, Record{EmailAccountID: uuid.New(), Endpoint: "https://push.example/x"}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mark failed: got %v, want ErrNotFound", err)
	}
	if err := repo.TouchSeen(ctx, Record{EmailAccountID: uuid.New(), Endpoint: "https://push.example/x"}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("touch seen: got %v, want ErrNotFound", err)
	}
}
