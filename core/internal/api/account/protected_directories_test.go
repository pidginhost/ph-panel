package account

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeProtectedDirectoryPathRejectsTraversal(t *testing.T) {
	for _, input := range []string{"../private", "/../private", `/private\..\secret`, "/private\x00secret"} {
		if got, code := normalizeProtectedDirectoryPath(input); code == "" {
			t.Fatalf("normalizeProtectedDirectoryPath(%q) = %q, want error", input, got)
		}
	}
}

func TestNormalizeProtectedDirectoryPathCleansLocation(t *testing.T) {
	got, code := normalizeProtectedDirectoryPath("private//area/")
	if code != "" {
		t.Fatalf("normalizeProtectedDirectoryPath returned %q", code)
	}
	if got != "/private/area" {
		t.Fatalf("path = %q, want /private/area", got)
	}
}

// The node refuses these paths, and with them every web change of the account.
func TestNormalizeProtectedDirectoryPathRejectsWhatTheNodeRefuses(t *testing.T) {
	for _, input := range []string{
		"/my files", "/a\u00a0b", "/it's", `/a"b`, "/a{b", "/a}b", "/a;b", "/a$b", "/a#b", "/a?b", "/a..b",
		"/.well-known/acme-challenge", "/.well-known/acme-challenge/x", "/__phpanel_errors",
	} {
		if got, code := normalizeProtectedDirectoryPath(input); code != "invalid_protected_directory_path" {
			t.Errorf("normalizeProtectedDirectoryPath(%q) = %q, %q; want it refused", input, got, code)
		}
	}
	for _, input := range []string{"/", "/private", "/a.b/c-d_e~f", "/.well-known", "/poze-vară", "/a(b)&c"} {
		if got, code := normalizeProtectedDirectoryPath(input); code != "" || got != input {
			t.Errorf("normalizeProtectedDirectoryPath(%q) = %q, %q; want it unchanged", input, got, code)
		}
	}
}

func TestProtectedPathChecksEachPercentEscape(t *testing.T) {
	for _, path := range []string{"/50%/my%20files", "/my%20files/50%", "/%%2f"} {
		w := httptest.NewRecorder()
		require.True(t, refuseEncodedPath(w, path), path)
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	}
	require.False(t, refuseEncodedPath(httptest.NewRecorder(), "/50%/100%"))
}
