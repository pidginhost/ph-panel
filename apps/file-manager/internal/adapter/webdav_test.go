package adapter

import (
	"os"
	"testing"
)

// TestWebDAVAdapter_Integration runs the shared adapter contract suite against a real WebDAV server.
//
// To run locally, start a WebDAV server via docker-compose.test.yml:
//
//	docker compose -f docker-compose.test.yml up -d
//
// Then:
//
//	WEBDAV_TEST_URL=http://localhost:8082 WEBDAV_TEST_USER=test WEBDAV_TEST_PASS=test \
//	  go test -v -run TestWebDAVAdapter_Integration ./internal/adapter/
func TestWebDAVAdapter_Integration(t *testing.T) {
	url := os.Getenv("WEBDAV_TEST_URL")
	if url == "" {
		t.Skip("Skipping WebDAV integration test: set WEBDAV_TEST_URL to enable")
	}
	user := os.Getenv("WEBDAV_TEST_USER")
	pass := os.Getenv("WEBDAV_TEST_PASS")
	if user == "" {
		user = "test"
	}
	if pass == "" {
		pass = "test"
	}

	caps := AdapterCapabilities{
		SupportsChmod:       false, // WebDAV has no chmod
		SupportsHiddenFiles: true,  // WebDAV lists dotfiles
		ErrorsOnListMissing: true,  // WebDAV returns 404 for missing dirs
		SupportsConcurrent:  true,  // HTTP-based, concurrent-safe
		// Note: the bytemark/webdav test image (Apache mod_dav under Rosetta/amd64)
		// has buggy directory-level DELETE/MOVE/COPY. File-level operations work fine.
		// A native arm64 WebDAV server or a production Nextcloud/ownCloud instance
		// will pass the full suite.
	}

	AdapterIntegrationSuiteWithCaps(t, func(t *testing.T) (StorageAdapter, string) {
		t.Helper()

		rootPath := "/test_" + sanitizeTestName(t.Name())

		a, err := NewWebDAVAdapter(WebDAVConfig{
			URL:      url,
			Username: user,
			Password: pass,
			RootPath: rootPath,
		})
		if err != nil {
			t.Fatalf("connect to WebDAV server: %v", err)
		}

		// Create root dir
		if err := a.mkdirAll(rootPath); err != nil {
			t.Fatalf("create test root: %v", err)
		}

		t.Cleanup(func() {
			a.client.RemoveAll(rootPath) //nolint:errcheck
		})

		return a, rootPath
	}, caps)
}

func sanitizeTestName(name string) string {
	var b []byte
	for _, c := range name {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			b = append(b, byte(c))
		} else {
			b = append(b, '_')
		}
	}
	return string(b)
}
