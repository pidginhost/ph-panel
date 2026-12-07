package repo_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestSystemSettingsCreateAndUpdateIfJSONRevision(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	key := "test.revision." + uuid.NewString()
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key) })
	r := repo.NewSystemSettingsRepo(db)
	ctx := t.Context()

	ok, err := r.UpdateIfJSONRevision(ctx, key, 0, `{"revision":1}`)
	require.NoError(t, err)
	assert.False(t, ok, "update of an absent key")

	ok, err = r.CreateAll(ctx, map[string]string{key: `{"revision":1}`})
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = r.CreateAll(ctx, map[string]string{key: `{"revision":9}`})
	require.NoError(t, err)
	assert.False(t, ok, "create must not overwrite")

	ok, err = r.UpdateIfJSONRevision(ctx, key, 2, `{"revision":3}`)
	require.NoError(t, err)
	assert.False(t, ok, "stale revision")

	// Two writers holding the same revision: exactly one wins.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			ok, err := r.UpdateIfJSONRevision(ctx, key, 1, `{"revision":2}`)
			assert.NoError(t, err)
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(1), wins.Load())

	got, err := r.Get(ctx, key)
	require.NoError(t, err)
	assert.JSONEq(t, `{"revision":2}`, got)
}

func TestSystemSettingsCreateAllIsAllOrNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	prefix := "test.createall." + uuid.NewString()
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM system_settings WHERE key LIKE $1`, prefix+"%") })
	r := repo.NewSystemSettingsRepo(db)
	ctx := t.Context()
	a, b, c := prefix+".a", prefix+".b", prefix+".c"

	ok, err := r.CreateAll(ctx, map[string]string{b: "first"})
	require.NoError(t, err)
	require.True(t, ok)

	// b exists, so neither a nor c may be written.
	ok, err = r.CreateAll(ctx, map[string]string{a: "x", b: "x", c: "x"})
	require.NoError(t, err)
	assert.False(t, ok)
	got, err := r.GetByPrefix(ctx, prefix)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{b: "first"}, got)

	// Concurrent writers of the same key set: exactly one wins.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			ok, err := r.CreateAll(ctx, map[string]string{a: "w", c: string(rune('0' + i))})
			assert.NoError(t, err)
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(1), wins.Load())
}
