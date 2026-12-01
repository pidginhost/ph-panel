package account

import "testing"

func TestNormalizeSubdomainDocumentRoot(t *testing.T) {
	const home = "/home/alice"
	tests := []struct {
		name    string
		input   string
		home    string
		want    string
		wantErr bool
	}{
		{name: "relative", input: "public_html/blog", home: home, want: "public_html/blog"},
		{name: "relative addon style", input: "blog.example.com", home: home, want: "blog.example.com"},
		{name: "relative cleaned", input: " ./public_html//blog/ ", home: home, want: "public_html/blog"},
		{name: "absolute under home", input: "/home/alice/public_html/shop", home: home, want: "public_html/shop"},
		{name: "absolute under home with trailing slash", input: "/home/alice/shop/", home: home, want: "shop"},
		{name: "absolute under home with backslashes", input: `\home\alice\shop`, home: home, want: "shop"},
		{name: "home with trailing slash", input: "/home/alice/shop", home: "/home/alice/", want: "shop"},

		{name: "empty", input: "", home: home, wantErr: true},
		{name: "blank", input: "   ", home: home, wantErr: true},
		{name: "relative home", input: ".", home: home, wantErr: true},
		{name: "relative home with slash", input: "./", home: home, wantErr: true},
		{name: "relative home with repeated dots", input: "././", home: home, wantErr: true},
		{name: "absolute outside home", input: "/etc", home: home, wantErr: true},
		{name: "another tenant home", input: "/home/bob/public_html", home: home, wantErr: true},
		{name: "sibling sharing a prefix", input: "/home/alicex/public_html", home: home, wantErr: true},
		{name: "home itself", input: "/home/alice", home: home, wantErr: true},
		{name: "home itself with slash", input: "/home/alice/", home: home, wantErr: true},
		{name: "home itself with dot", input: "/home/alice/.", home: home, wantErr: true},
		{name: "absolute traversal out of home", input: "/home/alice/../bob/public_html", home: home, wantErr: true},
		{name: "absolute traversal inside home", input: "/home/alice/public_html/../shop", home: home, wantErr: true},
		{name: "double slash after home", input: "/home/alice//etc", home: home, wantErr: true},
		{name: "relative traversal", input: "../escape", home: home, wantErr: true},
		{name: "nested traversal", input: "public_html/../../etc", home: home, wantErr: true},
		{name: "leading slash tenant path", input: "/public_html", home: home, wantErr: true},
		{name: "shell metachar", input: "/home/alice/blog;curl evil", home: home, wantErr: true},
		{name: "space", input: "public html", home: home, wantErr: true},
		{name: "newline", input: "public_html\nroot /etc", home: home, wantErr: true},
		{name: "absolute with unknown home", input: "/home/alice/shop", home: "", wantErr: true},
		{name: "absolute with root home", input: "/shop", home: "/", wantErr: true},
		{name: "absolute with relative home", input: "/home/alice/shop", home: "home/alice", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, errCode := normalizeSubdomainDocumentRoot(tt.input, tt.home)
			if tt.wantErr {
				if errCode != "invalid_document_root" || got != "" {
					t.Fatalf("normalizeSubdomainDocumentRoot(%q, %q) = (%q, %q), want rejection", tt.input, tt.home, got, errCode)
				}
				return
			}
			if errCode != "" || got != tt.want {
				t.Fatalf("normalizeSubdomainDocumentRoot(%q, %q) = (%q, %q), want %q", tt.input, tt.home, got, errCode, tt.want)
			}
		})
	}
}
