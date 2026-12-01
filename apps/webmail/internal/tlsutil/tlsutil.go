// Package tlsutil holds small TLS helpers shared by the webmail outbound
// clients (IMAP/SMTP, agent DAV proxy, CalDAV/CardDAV backends).
package tlsutil

import (
	"crypto/x509"
	"fmt"
	"os"
)

// LoadRootCAs parses a PEM bundle into a certificate pool. An empty path
// returns a nil pool so the dialer falls back to the system roots. A path that
// cannot be read or contains no certificates is an error, so a misconfigured CA
// fails closed at construction rather than silently reverting to system roots or
// unverified TLS.
func LoadRootCAs(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(file) // #nosec G304 -- operator-supplied CA bundle path from config.
	if err != nil {
		return nil, fmt.Errorf("tlsutil: read root CA %q: %w", file, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("tlsutil: no certificates parsed from %q", file)
	}
	return pool, nil
}
