package impersonation_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
)

// fakeStore mimics the GETDEL single-use semantics of the Redis store
// without needing a live Redis: the payload is keyed by the raw code
// and Consume removes it on first read.
type fakeStore struct {
	items map[string][]byte
}

func newFakeStore() *fakeStore { return &fakeStore{items: map[string][]byte{}} }

func (f *fakeStore) CreateImpersonationHandoff(_ context.Context, code string, payload []byte, _ time.Duration) error {
	f.items[code] = payload
	return nil
}

func (f *fakeStore) ConsumeImpersonationHandoff(_ context.Context, code string) ([]byte, error) {
	body, ok := f.items[code]
	if !ok {
		return nil, nil
	}
	delete(f.items, code) // single-use
	return body, nil
}

func TestCreateConsumeRoundTrip(t *testing.T) {
	store := newFakeStore()
	actor := auth.Actor{UserID: uuid.New(), SessionVersion: 2, Parent: &auth.Actor{UserID: uuid.New(), SessionVersion: 5}}
	target := uuid.New()

	code, err := impersonation.Create(t.Context(), store, actor, target, impersonation.DefaultTTL)
	require.NoError(t, err)
	require.NotEmpty(t, code)

	gotActor, gotTarget, ok, err := impersonation.Consume(t.Context(), store, code)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, actor, gotActor)
	assert.Equal(t, target, gotTarget)
}

func TestConsumeIsSingleUse(t *testing.T) {
	store := newFakeStore()
	code, err := impersonation.Create(t.Context(), store, auth.Actor{UserID: uuid.New()}, uuid.New(), impersonation.DefaultTTL)
	require.NoError(t, err)

	_, _, ok, err := impersonation.Consume(t.Context(), store, code)
	require.NoError(t, err)
	require.True(t, ok)

	// Second consume of the same code must fail — the code was burned.
	_, _, ok, err = impersonation.Consume(t.Context(), store, code)
	require.NoError(t, err)
	assert.False(t, ok, "a handoff code must not be reusable")
}

func TestConsumeUnknownCode(t *testing.T) {
	store := newFakeStore()
	_, _, ok, err := impersonation.Consume(t.Context(), store, "does-not-exist")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestConsumeEmptyCode(t *testing.T) {
	store := newFakeStore()
	_, _, ok, err := impersonation.Consume(t.Context(), store, "")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestCreateGeneratesUniqueHighEntropyCodes(t *testing.T) {
	store := newFakeStore()
	seen := map[string]struct{}{}
	for i := 0; i < 256; i++ {
		code, err := impersonation.Create(t.Context(), store, auth.Actor{UserID: uuid.New()}, uuid.New(), impersonation.DefaultTTL)
		require.NoError(t, err)
		// 32 random bytes -> 43 base64url chars (no padding).
		assert.GreaterOrEqual(t, len(code), 43, "code must carry >=256 bits of entropy")
		_, dup := seen[code]
		require.False(t, dup, "codes must be unique")
		seen[code] = struct{}{}
	}
}
