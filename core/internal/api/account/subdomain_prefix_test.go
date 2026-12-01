package account

import "testing"

func TestNormalizeSubdomainPrefix(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"blog", "blog", true},
		{"Blog", "blog", true},       // lowercased
		{"  blog  ", "blog", true},   // trimmed
		{"dev.api", "dev.api", true}, // multi-label
		{"a1-b2", "a1-b2", true},     // interior hyphen
		{"", "", false},              // empty (the bug)
		{"   ", "", false},           // whitespace only
		{"-bad", "", false},          // leading hyphen
		{"bad-", "", false},          // trailing hyphen
		{"has space", "", false},     // space
		{"@", "", false},             // not a label
		{"a..b", "", false},          // empty label
		{"under_score", "", false},   // underscore not allowed
	}
	for _, c := range cases {
		got, ok := normalizeSubdomainPrefix(c.in)
		if ok != c.wantOK || (ok && got != c.want) {
			t.Errorf("normalizeSubdomainPrefix(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.wantOK)
		}
	}
}
