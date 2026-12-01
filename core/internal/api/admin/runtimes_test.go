package admin

import "testing"

func TestNormalizeRuntimePackagesCanonicalizesPlatformKeys(t *testing.T) {
	got := normalizeRuntimePackages(map[string][]string{
		"ubuntu": {"php8.4-fpm", "php8.4-cli"},
		"alma":   {"php-fpm"},
	})

	if _, ok := got["ubuntu"]; ok {
		t.Fatalf("ubuntu key was not canonicalized: %v", got)
	}
	if _, ok := got["alma"]; ok {
		t.Fatalf("alma key was not canonicalized: %v", got)
	}
	if len(got["debian"]) != 2 || got["debian"][0] != "php8.4-fpm" {
		t.Fatalf("debian packages = %v", got["debian"])
	}
	if len(got["rhel"]) != 1 || got["rhel"][0] != "php-fpm" {
		t.Fatalf("rhel packages = %v", got["rhel"])
	}
}

func TestSameLabelSetIgnoresOrder(t *testing.T) {
	if !sameLabelSet([]string{"edge", "wp"}, []string{"wp", "edge"}) {
		t.Fatal("sameLabelSet should ignore ordering")
	}
}
