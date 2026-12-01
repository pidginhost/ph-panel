package agentclient_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Reading application data also processes the TLS 1.3 session ticket, so
// the next connection can actually exercise the resumed-handshake path.
func handshakeSession(t *testing.T, clientCfg, serverCfg *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	defer func() { require.NoError(t, clientConn.Close()) }()
	defer func() { require.NoError(t, serverConn.Close()) }()
	require.NoError(t, clientConn.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, serverConn.SetDeadline(time.Now().Add(5*time.Second)))

	done := make(chan error, 1)
	go func() {
		server := tls.Server(serverConn, serverCfg)
		_, err := server.Write([]byte{1})
		done <- err
	}()
	client := tls.Client(clientConn, clientCfg)
	err := client.Handshake()
	if err == nil {
		var data [1]byte
		_, err = client.Read(data[:])
	}
	require.NoError(t, clientConn.Close())
	serverErr := <-done
	if err == nil {
		require.NoError(t, serverErr)
	}
	return client.ConnectionState(), err
}

func TestNodeTLSResumptionKeepsPeerVerification(t *testing.T) {
	for _, withConnectionVerifier := range []bool{false, true} {
		name := "peer verifier only"
		if withConnectionVerifier {
			name = "peer and connection verifiers"
		}
		t.Run(name, func(t *testing.T) {
			ca := newTestCA(t)
			base := chainOnlyBase(ca)
			verifyChain := base.VerifyConnection
			base.VerifyConnection = nil
			if withConnectionVerifier {
				base.VerifyConnection = verifyChain
			}
			base.ServerName = "agent"
			base.ClientSessionCache = tls.NewLRUClientSessionCache(1)
			revoked := false
			revocationErr := errors.New("agent certificate revoked")
			calls := 0
			base.VerifyPeerCertificate = func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
				calls++
				require.Empty(t, verifiedChains, "standard verification is disabled")
				require.NotEmpty(t, rawCerts)
				leaf, err := x509.ParseCertificate(rawCerts[0])
				require.NoError(t, err)
				if err := verifyChain(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); err != nil {
					return err
				}
				if revoked {
					return revocationErr
				}
				return nil
			}
			nodes := mustNodeTLS(t, base)
			server := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{ca.agentLeaf(t, nodeA)}}

			state, err := handshakeSession(t, nodes.ForNode(nodeA), server)
			require.NoError(t, err)
			require.False(t, state.DidResume)
			require.Equal(t, 1, calls, "the peer callback runs once per handshake")

			state, err = handshakeSession(t, nodes.ForNode(nodeA), server)
			require.NoError(t, err)
			require.True(t, state.DidResume, "the test must exercise session resumption")
			// A previously accepted leaf must stop working when the base
			// verifier withdraws trust, even if a ticket is still cached.
			revoked = true
			_, err = handshakeSession(t, nodes.ForNode(nodeA), server)
			require.ErrorIs(t, err, revocationErr)
			require.Equal(t, 3, calls)
		})
	}
}

func TestNodeTLSResumptionKeepsNodePin(t *testing.T) {
	ca := newTestCA(t)
	base := chainOnlyBase(ca)
	base.ServerName = "agent"
	base.ClientSessionCache = tls.NewLRUClientSessionCache(1)
	nodes := mustNodeTLS(t, base)
	server := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{ca.agentLeaf(t, nodeA)}}

	state, err := handshakeSession(t, nodes.ForNode(nodeA), server)
	require.NoError(t, err)
	require.False(t, state.DidResume)
	state, err = handshakeSession(t, nodes.ForNode(nodeA), server)
	require.NoError(t, err)
	require.True(t, state.DidResume)

	_, err = handshakeSession(t, nodes.ForNode(nodeB), server)
	require.ErrorContains(t, err, "does not match node")
}
