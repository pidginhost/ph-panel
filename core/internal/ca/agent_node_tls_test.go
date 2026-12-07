package ca_test

import (
	"context"
	"crypto/tls"
	"net"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
)

// handshakeWith runs a real TLS handshake from client against a server
// presenting serverCert and returns the client side's error.
func handshakeWith(t *testing.T, client *tls.Config, serverCert tls.Certificate) error {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	server := tls.Server(serverConn, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Handshake()
		_ = server.Close()
	}()
	err := tls.Client(clientConn, client).Handshake()
	_ = clientConn.Close()
	<-done
	return err
}

// Agent leaves are all signed by the panel CA and carry no SANs, so the
// dial config must pin the node being dialed: otherwise the agent of any
// node can answer at another node's address and take its pushes.
func TestAgentNodeTLSOnlyAcceptsTheDialedNode(t *testing.T) {
	fleet := catest.NewFleet(t)
	nodes, err := fleet.Manager.AgentNodeTLS(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)

	target, other := uuid.New(), uuid.New()

	err = handshakeWith(t, nodes.ForNode(target.String()), fleet.AgentLeaf(t, other))
	require.Error(t, err, "another node's valid leaf must not satisfy a dial to target")
	require.ErrorContains(t, err, "does not match node")

	require.NoError(t, handshakeWith(t, nodes.ForNode(target.String()), fleet.AgentLeaf(t, target)))
}

// A leaf naming the right node but issued by another CA fails the chain
// check the node pin sits on top of.
func TestAgentNodeTLSStillVerifiesTheChain(t *testing.T) {
	fleet, rogue := catest.NewFleet(t), catest.NewFleet(t)
	nodes, err := fleet.Manager.AgentNodeTLS(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)

	target := uuid.New()
	err = handshakeWith(t, nodes.ForNode(target.String()), rogue.AgentLeaf(t, target))
	require.ErrorContains(t, err, "verify agent cert chain")
}

// The panel presents its own leaf to the agent on every dial.
func TestAgentNodeTLSPresentsThePanelLeaf(t *testing.T) {
	fleet := catest.NewFleet(t)
	panelLeaf, err := fleet.Manager.EnsurePanelCert(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)
	nodes, err := fleet.Manager.AgentNodeTLS(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)

	cfg := nodes.ForNode(uuid.NewString())
	require.Len(t, cfg.Certificates, 1)
	require.Equal(t, panelLeaf.Certificate[0], cfg.Certificates[0].Certificate[0])
	require.Equal(t, uint16(tls.VersionTLS13), cfg.MinVersion)
}
