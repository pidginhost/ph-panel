package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidAppConnectionProtocol(t *testing.T) {
	allowed := []struct{ app, protocol string }{
		{"file-manager", "ftp"},
		{"db-manager", "mysql"},
		{"db-manager", "postgresql"},
		{"webmail", "imap"},
	}
	for _, tc := range allowed {
		assert.True(t, ValidAppConnectionProtocol(tc.app, tc.protocol), "%s/%s", tc.app, tc.protocol)
	}

	refused := []struct{ app, protocol string }{
		// "local" would serve the panel VM's own filesystem to the tenant.
		{"file-manager", "local"},
		// "agent" credentials are minted by core at launch, never stored.
		{"file-manager", "agent"},
		{"db-manager", "agent"},
		// Documented once, but the web adapter factory has no SFTP backend.
		{"file-manager", "sftp"},
		{"file-manager", ""},
		{"file-manager", "FTP"},
		{"file-manager", " ftp"},
		{"db-manager", "ftp"},
		{"webmail", "local"},
		// dns-manager launches always use the panel provider; a stored
		// connection is never read.
		{"dns-manager", "powerdns"},
		{"unknown-app", "ftp"},
		{"", "ftp"},
	}
	for _, tc := range refused {
		assert.False(t, ValidAppConnectionProtocol(tc.app, tc.protocol), "%s/%q", tc.app, tc.protocol)
	}
}
