package mailclient

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestForDomainUsesTheDomainMailHost(t *testing.T) {
	require.Equal(t, Settings{
		Incoming: Server{Protocol: "imap", Host: "mail.example.com", Port: 993, Security: SecurityTLS},
		Outgoing: Server{Protocol: "smtp", Host: "mail.example.com", Port: 587, Security: SecuritySTARTTLS},
	}, ForDomain("example.com"))
}

func TestForDomainCanonicalisesTheName(t *testing.T) {
	for _, name := range []string{"Example.COM", " example.com ", "example.com."} {
		require.Equal(t, "mail.example.com", ForDomain(name).Incoming.Host, name)
	}
}
