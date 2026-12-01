package account

import "testing"

func TestDocumentRootInUse(t *testing.T) {
	const home = "/home/acme"
	tests := []struct {
		name   string
		root   string
		others []string
		want   bool
	}{
		{"no other site", "sites/b", nil, false},
		{"same directory", "public_html", []string{"public_html"}, true},
		{"empty means public_html", "public_html", []string{""}, true},
		{"other site inside it", "public_html", []string{"public_html/shop"}, true},
		{"it sits inside another site", "public_html/b.com", []string{"public_html"}, false},
		{"sibling with shared prefix", "sites/b", []string{"sites/blog"}, false},
		{"unclean path", "sites/b", []string{"sites/./b/"}, true},
		{"absolute path inside home", "sites/b", []string{"/home/acme/sites/b/x"}, true},
		{"absolute root inside home", "/home/acme/sites/b", []string{"sites/b"}, true},
		{"absolute path outside home keeps files", "sites/b", []string{"/srv/other"}, true},
		{"unmappable root keeps files", "/srv/b", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := documentRootInUse(home, tt.root, tt.others); got != tt.want {
				t.Fatalf("documentRootInUse(%q, %v) = %v, want %v", tt.root, tt.others, got, tt.want)
			}
		})
	}
}
