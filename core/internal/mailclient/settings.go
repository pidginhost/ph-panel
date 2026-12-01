// Package mailclient describes how a mail client reaches a mailbox the
// panel hosts. The Thunderbird autoconfig and Outlook autodiscover
// endpoints and the account panel's client setup card all read these
// values, so what a tenant is told always matches what clients discover.
package mailclient

import "strings"

// Security is how a client protects its connection to a server.
type Security string

const (
	// SecurityTLS is TLS from the first byte (IMAPS on 993).
	SecurityTLS Security = "tls"
	// SecuritySTARTTLS is a plain connection upgraded with STARTTLS
	// (SMTP submission on 587).
	SecuritySTARTTLS Security = "starttls"
)

// Server is one endpoint a client connects to.
type Server struct {
	Protocol string   `json:"protocol"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Security Security `json:"security"`
}

// Settings are the incoming and outgoing servers for a mail domain.
// Clients log in to both with the mailbox's full address.
type Settings struct {
	Incoming Server `json:"incoming"`
	Outgoing Server `json:"outgoing"`
}

// ForDomain returns the settings for mailboxes on domain, a domain whose
// mail the panel delivers locally.
func ForDomain(domain string) Settings {
	host := "mail." + strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	return Settings{
		Incoming: Server{Protocol: "imap", Host: host, Port: 993, Security: SecurityTLS},
		Outgoing: Server{Protocol: "smtp", Host: host, Port: 587, Security: SecuritySTARTTLS},
	}
}
