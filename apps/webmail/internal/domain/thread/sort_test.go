package thread

import (
	"context"
	"math/rand/v2"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSortWithContextStable(t *testing.T) {
	type item struct{ key, order int }
	rng := rand.New(rand.NewPCG(1, 2))
	for n := 0; n < 130; n++ {
		items := make([]item, n)
		for i := range items {
			items[i] = item{rng.IntN(8), i}
		}
		want := append([]item{}, items...)
		sort.SliceStable(want, func(i, j int) bool { return want[i].key < want[j].key })
		b := &builder{ctx: context.Background()}
		sortWithContext(b, items, func(a, c item) bool { return a.key < c.key })
		require.NoError(t, b.err)
		require.Equal(t, want, items, "length %d", n)
	}
}

func TestSortWithContextCancelsDuringComparisons(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	items := make([]int, 100_000)
	for i := range items {
		items[i] = len(items) - i
	}
	b := &builder{ctx: ctx}
	comparisons := 0
	sortWithContext(b, items, func(a, c int) bool {
		comparisons++
		if comparisons == 10 {
			cancel()
		}
		return a < c
	})
	require.ErrorIs(t, b.err, context.Canceled)
	require.LessOrEqual(t, comparisons, 10+ctxCheckInterval)
}
