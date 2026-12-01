package account

import "testing"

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
