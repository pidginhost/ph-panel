package adapter

import (
	"crypto/tls"
	"errors"
	"testing"

	"github.com/gonzalop/ftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FTPS carries the account password on the control channel, so the default
// has to verify the server certificate. Skipping verification is a choice the
// user makes per connection, not the only mode on offer.
func TestFTPTLSConfigVerifiesByDefault(t *testing.T) {
	cfg := ftpTLSConfig(FTPConfig{Host: "files.example.com"})

	assert.False(t, cfg.InsecureSkipVerify)
	assert.Equal(t, "files.example.com", cfg.ServerName)
	assert.Equal(t, uint16(tls.VersionTLS12), cfg.MinVersion)
}

func TestFTPTLSConfigHonoursExplicitOptOut(t *testing.T) {
	cfg := ftpTLSConfig(FTPConfig{Host: "files.example.com", InsecureSkipTLSVerify: true})

	assert.True(t, cfg.InsecureSkipVerify)
}

// cPanel hosts often present a self-signed certificate, but that is the
// user's call to make, not a default that silently applies to every host.
func TestCPanelTLSConfigVerifiesByDefault(t *testing.T) {
	cfg := cpanelTLSConfig(CPanelConfig{Host: "cpanel.example.com"})

	assert.False(t, cfg.InsecureSkipVerify)
	assert.Equal(t, "cpanel.example.com", cfg.ServerName)
	assert.Equal(t, uint16(tls.VersionTLS12), cfg.MinVersion)
}

func TestCPanelTLSConfigHonoursExplicitOptOut(t *testing.T) {
	cfg := cpanelTLSConfig(CPanelConfig{Host: "cpanel.example.com", InsecureSkipTLSVerify: true})

	assert.True(t, cfg.InsecureSkipVerify)
}

// With TLS required, a failed handshake is an error, never a silent downgrade
// that puts the password on the wire in the clear.
func TestNewFTPAdapterDoesNotFallBackToPlaintextWhenTLSRequired(t *testing.T) {
	var attempts int
	restore := stubFTPDialLogin(func(string, string, string, []ftp.Option) (*ftp.Client, error) {
		attempts++
		return nil, errors.New("handshake failed")
	})
	defer restore()

	_, err := NewFTPAdapter(FTPConfig{Host: "files.example.com", TLS: true})

	require.Error(t, err)
	assert.Equal(t, 1, attempts, "must not retry without TLS")
}

func TestNewFTPAdapterDoesNotProbeTLSWhenPlaintextSelected(t *testing.T) {
	var attempts int
	restore := stubFTPDialLogin(func(string, string, string, []ftp.Option) (*ftp.Client, error) {
		attempts++
		return nil, errors.New("handshake failed")
	})
	defer restore()

	_, err := NewFTPAdapter(FTPConfig{Host: "files.example.com"})

	require.Error(t, err)
	assert.Equal(t, 1, attempts, "the selected transport is attempted exactly once")
}

func stubFTPDialLogin(fn func(addr, user, pass string, opts []ftp.Option) (*ftp.Client, error)) func() {
	previous := ftpDialLogin
	ftpDialLogin = fn
	return func() { ftpDialLogin = previous }
}
