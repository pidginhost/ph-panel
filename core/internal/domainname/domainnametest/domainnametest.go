// Package domainnametest builds domain names for tests.
package domainnametest

import "strings"

// OfLength returns a valid domain name of exactly n characters:
// unique, filler labels of at most 63 characters, then example.com.
func OfLength(unique string, n int) string {
	const suffix = ".example.com"
	head := unique + suffix
	if n == len(head) {
		return head
	}
	// Filler of r characters before ".<unique>.example.com", split into m
	// labels of 1-63 characters joined by dots.
	r := n - len(head) - 1
	if r < 1 {
		panic("domainnametest: n too short")
	}
	m := (r + 64) / 64
	chars := r - (m - 1)
	labels := make([]string, m)
	for i := range labels {
		size := chars / m
		if i < chars%m {
			size++
		}
		labels[i] = strings.Repeat("a", size)
	}
	return strings.Join(labels, ".") + "." + head
}
