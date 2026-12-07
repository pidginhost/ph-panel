package agentclient_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

const (
	nodeA = "00000000-0000-0000-0000-00000000000a"
	nodeB = "00000000-0000-0000-0000-00000000000b"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse ca cert: %v", err)
	}
	return &testCA{cert: cert, key: key}
}

// agentLeaf issues the kind of leaf an agent serves: CN is the node id
// and there are no SANs.
func (ca *testCA) agentLeaf(t *testing.T, nodeID string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("leaf key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: nodeID},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("leaf cert: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}
}

// chainOnlyBase mirrors the panel's agent dial config: the hostname
// check is off because agent leaves have no SANs, and VerifyConnection
// checks the chain against the panel CA instead.
func chainOnlyBase(ca *testCA) *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		// #nosec G402 -- test mirror of the panel config; VerifyConnection checks the chain
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no certificate")
			}
			opts := x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
				return fmt.Errorf("verify chain: %w", err)
			}
			return nil
		},
	}
}

// handshake runs a real TLS handshake between client and a server that
// presents serverCert, and returns the client's error.
func handshake(t *testing.T, client *tls.Config, serverCert tls.Certificate) error {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	defer func() { _ = clientConn.Close() }()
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

func mustNodeTLS(t *testing.T, base *tls.Config) *agentclient.NodeTLS {
	t.Helper()
	n, err := agentclient.NewNodeTLS(base)
	if err != nil {
		t.Fatalf("NewNodeTLS: %v", err)
	}
	return n
}

// Every enrolled agent holds a leaf the panel CA signed, so the chain
// check alone lets node B's agent answer a dial meant for node A. The
// per-node config must refuse it.
func TestNodeTLSForNodeRejectsAnotherNodesLeaf(t *testing.T) {
	ca := newTestCA(t)
	nodes := mustNodeTLS(t, chainOnlyBase(ca))

	err := handshake(t, nodes.ForNode(nodeA), ca.agentLeaf(t, nodeB))
	if err == nil {
		t.Fatal("a dial to node A must not accept node B's leaf")
	}
	if !strings.Contains(err.Error(), "does not match node") {
		t.Fatalf("want a node mismatch, got %v", err)
	}

	if err := handshake(t, nodes.ForNode(nodeA), ca.agentLeaf(t, nodeA)); err != nil {
		t.Fatalf("node A's own leaf must be accepted: %v", err)
	}
}

// The node pin is added to the base verification, never instead of it:
// a leaf naming the right node but signed by another CA still fails.
func TestNodeTLSForNodeKeepsChainVerification(t *testing.T) {
	trusted := newTestCA(t)
	rogue := newTestCA(t)
	nodes := mustNodeTLS(t, chainOnlyBase(trusted))

	err := handshake(t, nodes.ForNode(nodeA), rogue.agentLeaf(t, nodeA))
	if err == nil {
		t.Fatal("a leaf from another CA must be rejected even with the right CN")
	}
	if !strings.Contains(err.Error(), "verify chain") {
		t.Fatalf("want the base chain check to fail, got %v", err)
	}
}

func TestNodeTLSForNodeRejectsEmptyNodeID(t *testing.T) {
	ca := newTestCA(t)
	nodes := mustNodeTLS(t, chainOnlyBase(ca))

	if err := handshake(t, nodes.ForNode(""), ca.agentLeaf(t, "")); err == nil {
		t.Fatal("a dial without a node id must not accept any leaf")
	}
}

// Each dial gets its own config; pinning one node must not leak into the
// base or into another node's config.
func TestNodeTLSForNodeReturnsIndependentConfigs(t *testing.T) {
	ca := newTestCA(t)
	base := chainOnlyBase(ca)
	nodes := mustNodeTLS(t, base)

	forA, forB := nodes.ForNode(nodeA), nodes.ForNode(nodeB)
	if forA == forB || forA == base {
		t.Fatal("ForNode must return a fresh config per call")
	}
	if err := handshake(t, forB, ca.agentLeaf(t, nodeB)); err != nil {
		t.Fatalf("node B's config must accept node B: %v", err)
	}
	if err := handshake(t, forA, ca.agentLeaf(t, nodeB)); err == nil {
		t.Fatal("node A's config must still reject node B")
	}
	if err := handshake(t, base, ca.agentLeaf(t, nodeB)); err != nil {
		t.Fatalf("the base config must be left as it was: %v", err)
	}
}

// With the hostname check off and no replacement, a pinned CN would be
// the only check left, and anyone can mint a self-signed leaf with any
// CN. Such a base is refused up front.
func TestNewNodeTLSRejectsBaseWithoutChainVerification(t *testing.T) {
	// #nosec G402 -- the insecure config is the input under test
	insecureBase := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}
	if _, err := agentclient.NewNodeTLS(insecureBase); err == nil {
		t.Fatal("a base that skips verification without replacing it must be rejected")
	}
	if _, err := agentclient.NewNodeTLS(nil); err == nil {
		t.Fatal("a nil base must be rejected")
	}
}
