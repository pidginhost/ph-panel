package thread

// sortWithContext is a stable merge sort with bounded work between
// cancellation checks. Standard-library sorts cannot stop mid-sort,
// which can hold a cancelled request in a large conversation's sort.
func sortWithContext[T any](b *builder, items []T, less func(T, T) bool) {
	if len(items) < 2 || !b.step() {
		return
	}
	src, dst := items, make([]T, len(items))
	flipped := false
	for width := 1; width < len(items); width *= 2 {
		for start := 0; start < len(items); start += 2 * width {
			mid := min(start+width, len(items))
			end := min(start+2*width, len(items))
			left, right := start, mid
			for out := start; out < end; out++ {
				if !b.step() {
					return
				}
				if left < mid && (right == end || !less(src[right], src[left])) {
					dst[out] = src[left]
					left++
				} else {
					dst[out] = src[right]
					right++
				}
			}
		}
		src, dst = dst, src
		flipped = !flipped
	}
	if flipped {
		for i := range items {
			if !b.step() {
				return
			}
			items[i] = src[i]
		}
	}
}

func stringLess(a, b string) bool { return a < b }
