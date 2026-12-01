package adapter

import (
	"os"
	"testing"
	"time"
)

// TestFTPAdapter_Integration runs the shared adapter contract suite against a real FTP server.
//
// To run this test locally, start an FTP server:
//
//	docker run -d --name test-ftp -p 2121:21 -p 21000-21010:21000-21010 \
//	  -e FTP_USER_NAME=test -e FTP_USER_PASS=test -e FTP_USER_HOME=/home/test \
//	  -e "ADDED_FLAGS=-d -d" \
//	  -e "MIN_PORT=21000" -e "MAX_PORT=21010" \
//	  stilliard/pure-ftpd
//
// Then set the env var:
//
//	FTP_TEST_HOST=localhost FTP_TEST_PORT=2121 FTP_TEST_USER=test FTP_TEST_PASS=test go test -v -run TestFTPAdapter_Integration ./internal/adapter/
func TestFTPAdapter_Integration(t *testing.T) {
	host := os.Getenv("FTP_TEST_HOST")
	if host == "" {
		t.Skip("Skipping FTP integration test: set FTP_TEST_HOST to enable")
	}

	port := 21
	if p := os.Getenv("FTP_TEST_PORT"); p != "" {
		var n int
		for _, c := range p {
			n = n*10 + int(c-'0')
		}
		port = n
	}
	user := os.Getenv("FTP_TEST_USER")
	pass := os.Getenv("FTP_TEST_PASS")
	if user == "" {
		user = "test"
	}
	if pass == "" {
		pass = "test"
	}

	caps := AdapterCapabilities{
		SupportsChmod:       false, // FTP SITE CHMOD is server-dependent
		SupportsHiddenFiles: false, // vsftpd does not list dotfiles reliably
		ErrorsOnListMissing: false, // FTP servers may return empty list
		SupportsConcurrent:  false, // Single FTP control connection is not concurrent-safe
	}

	AdapterIntegrationSuiteWithCaps(t, func(t *testing.T) (StorageAdapter, string) {
		t.Helper()

		// Each test gets its own subdirectory to avoid interference
		rootPath := "/home/" + user + "/test_" + t.Name()

		cfg := FTPConfig{
			Host:     host,
			Port:     port,
			Username: user,
			Password: pass,
			RootPath: rootPath,
			Timeout:  10 * time.Second,
		}
		a, err := NewFTPAdapter(cfg)
		if err != nil {
			t.Fatalf("connect to FTP server: %v", err)
		}

		// Create the test root directory
		if err := a.mkdirAll(rootPath); err != nil {
			t.Fatalf("create test root: %v", err)
		}

		t.Cleanup(func() {
			a.client.RemoveDirRecursive(rootPath) //nolint:errcheck
			a.Close()                             //nolint:errcheck
		})

		return a, rootPath
	}, caps)
}
