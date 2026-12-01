package mailclient

import "testing"

// TestTLSServerNameOverride pins the decoupling of the dial host from
// the verified TLS name. On an IP-dialed bare-VM the host cert is a
// managed cert carrying the host FQDN but no IP SAN,
// so dialing by IP with ServerName=IP fails verification. Setting
// TLSServerName to the FQDN lets the client dial the IP while still
// fully verifying the cert against its FQDN SAN — no InsecureTLS, no
// custom CA required.
func TestTLSServerNameOverride(t *testing.T) {
	cfg := Config{
		IMAPHost:      "192.0.2.10",
		SMTPHost:      "192.0.2.10",
		TLSServerName: "mail.example.com",
	}

	if got := cfg.imapTLS().ServerName; got != "mail.example.com" {
		t.Errorf("imap ServerName = %q, want the FQDN override", got)
	}
	if got := cfg.smtpTLS().ServerName; got != "mail.example.com" {
		t.Errorf("smtp ServerName = %q, want the FQDN override", got)
	}
}

// TestTLSServerNameDefaultsToHost pins the fallback: with no override,
// verification uses the dial host as before (FQDN-dialed deployments
// are unaffected).
func TestTLSServerNameDefaultsToHost(t *testing.T) {
	cfg := Config{IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com"}
	if got := cfg.imapTLS().ServerName; got != "imap.example.com" {
		t.Errorf("imap ServerName = %q, want the IMAP host", got)
	}
	if got := cfg.smtpTLS().ServerName; got != "smtp.example.com" {
		t.Errorf("smtp ServerName = %q, want the SMTP host", got)
	}
}

func TestServerAddressBracketsIPv6(t *testing.T) {
	tests := []struct {
		host string
		port string
		want string
	}{
		{host: "mail.example.com", port: "993", want: "mail.example.com:993"},
		{host: "192.0.2.10", port: "993", want: "192.0.2.10:993"},
		{host: "2001:db8::10", port: "993", want: "[2001:db8::10]:993"},
		{host: "[2001:db8::10]", port: "993", want: "[2001:db8::10]:993"},
	}
	for _, tt := range tests {
		if got := serverAddress(tt.host, tt.port); got != tt.want {
			t.Errorf("serverAddress(%q, %q) = %q, want %q", tt.host, tt.port, got, tt.want)
		}
	}
}

func TestTLSServerNameUnbracketsIPv6Host(t *testing.T) {
	cfg := Config{IMAPHost: "[2001:db8::10]", SMTPHost: "[2001:db8::20]"}
	if got := cfg.imapTLS().ServerName; got != "2001:db8::10" {
		t.Errorf("imap ServerName = %q, want the bare IPv6 address", got)
	}
	if got := cfg.smtpTLS().ServerName; got != "2001:db8::20" {
		t.Errorf("smtp ServerName = %q, want the bare IPv6 address", got)
	}
}
