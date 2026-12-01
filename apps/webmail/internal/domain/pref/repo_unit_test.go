package pref

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRepo_RejectsNilAccountID(t *testing.T) {
	repo := NewRepo(nil)
	ctx := context.Background()

	if _, err := repo.Get(ctx, uuid.Nil, nil); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("get nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := repo.Get(ctx, uuid.Nil, []string{"a"}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("get nil account id with keys: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.Set(ctx, uuid.Nil, "user@example.com", map[string]json.RawMessage{
		"a": json.RawMessage(`1`),
	}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("set nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if err := repo.UpdateSavedSearches(ctx, uuid.Nil, "user@example.com", func(_ []byte) ([]byte, error) { return nil, nil }); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("UpdateSavedSearches nil account id: got %v, want ErrInvalidAccountID", err)
	}
}

func TestIsReservedKey(t *testing.T) {
	cases := []struct {
		name string
		key  string
		want bool
	}{
		{"saved-searches", ReservedKeySavedSearches, true},
		{"empty", "", false},
		{"plain pref", "display.density", false},
		{"saved-searches prefix only", "search.saved_searches.extra", false},
		{"saved-searches trailing space", "search.saved_searches ", false},
		{"saved-searches zero width suffix", "search.saved_searches\u200b", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsReservedKey(tc.key); got != tc.want {
				t.Fatalf("IsReservedKey(%q): got %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

func TestUpdateSavedSearches_NilFn(t *testing.T) {
	repo := NewRepo(nil)
	err := repo.UpdateSavedSearches(context.Background(), uuid.New(), "u@example.com", nil)
	if err == nil || !errorContains(err, "non-nil fn") {
		t.Fatalf("expected non-nil fn error, got %v", err)
	}
}

func TestAdvisoryLockKey_DeterministicAndUsesFullUUID(t *testing.T) {
	// Same UUID must produce the same (hi, lo); different UUIDs
	// must use the full UUID, not just a short suffix. The first
	// invariant is the load-bearing one: pg_advisory_xact_lock is
	// value-keyed so non-determinism would split same-account writers
	// across locks.
	a := uuid.MustParse("00112233-4455-6677-8899-aabbccddeeff")
	hi1, lo1 := advisoryLockKey(a)
	hi2, lo2 := advisoryLockKey(a)
	if hi1 != hi2 || lo1 != lo2 {
		t.Fatalf("advisoryLockKey not deterministic: (%d,%d) vs (%d,%d)", hi1, lo1, hi2, lo2)
	}
	b := uuid.MustParse("ffeeddcc-bbaa-9988-7766-aabbccddeeff")
	hi3, lo3 := advisoryLockKey(b)
	if hi1 == hi3 && lo1 == lo3 {
		t.Fatalf("UUIDs with the same trailing bytes unexpectedly collide: (%d,%d)", hi1, lo1)
	}
}

func errorContains(err error, needle string) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), needle)
}
