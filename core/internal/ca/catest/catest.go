// Package catest builds panel CA material for tests that exercise the
// agent mTLS dial path: a CA held in memory, the panel's per-node dial
// config, agent leaves shaped like the ones RenewCert issues, and a
// loopback listener that answers a TLS handshake as an agent would.
package catest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// Fleet is a panel CA backed by an in-memory PKI store.
type Fleet struct {
	Manager *ca.Manager
}

// NewFleet generates a fresh panel CA.
func NewFleet(t testing.TB) *Fleet {
	t.Helper()
	mgr, err := ca.LoadOrGenerate(context.Background(), &memPKIRepo{items: map[models.PKIMaterialKind]*models.PKIMaterial{}})
	if err != nil {
		t.Fatalf("catest: generate CA: %v", err)
	}
	return &Fleet{Manager: mgr}
}

// NodeTLS returns the panel's per-node agent dial material.
func (f *Fleet) NodeTLS(t testing.TB) *agentclient.NodeTLS {
	t.Helper()
	nodes, err := f.Manager.AgentNodeTLS(context.Background(), ca.PanelCertSANs{})
	if err != nil {
		t.Fatalf("catest: agent node TLS: %v", err)
	}
	return nodes
}

// AgentLeaf issues the leaf a renewed agent serves: CN is the node id,
// there are no SANs, and the chain ends in the panel CA.
func (f *Fleet) AgentLeaf(t testing.TB, nodeID uuid.UUID) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("catest: agent key: %v", err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: nodeID.String()}}, key)
	if err != nil {
		t.Fatalf("catest: agent csr: %v", err)
	}
	certPEM, err := f.Manager.SignCSR(csr, ca.SignOpts{CommonName: nodeID.String(), IsClient: true})
	if err != nil {
		t.Fatalf("catest: sign agent csr: %v", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("catest: signed agent cert is not PEM")
	}
	return tls.Certificate{Certificate: [][]byte{block.Bytes, f.Manager.CertDER()}, PrivateKey: key}
}

// ServeAgentTLS listens on loopback and completes the TLS handshake of
// every connection with leaf, advertising HTTP/2 so a gRPC client gets
// past ALPN. Nothing is served after the handshake; the test only cares
// whether both peers authenticated. It returns an agent_url and the first
// handshake's result, so an unrelated RPC error cannot mask a TLS failure.
func (f *Fleet) ServeAgentTLS(t testing.TB, leaf tls.Certificate) (string, <-chan error) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(f.Manager.Cert())
	lis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{leaf},
		NextProtos:   []string{"h2"},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    roots,
	})
	if err != nil {
		t.Fatalf("catest: listen: %v", err)
	}
	var wg sync.WaitGroup
	var first sync.Once
	handshake := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Bound cleanup even if a client never sends its handshake.
				err := conn.SetDeadline(time.Now().Add(5 * time.Second))
				if err == nil {
					err = conn.(*tls.Conn).Handshake()
				}
				first.Do(func() { handshake <- err })
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = lis.Close()
		wg.Wait()
	})
	return "https://" + lis.Addr().(*net.TCPAddr).String(), handshake
}

// RequireHandshake proves a connection completed mTLS in both directions.
func RequireHandshake(t testing.TB, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("catest: mTLS handshake failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("catest: no completed mTLS handshake")
	}
}

// memPKIRepo is an in-memory ca.PKIRepo. The mutex gives LoadOrInsert
// the same serialisation the real repo gets from its advisory lock.
type memPKIRepo struct {
	mu    sync.Mutex
	items map[models.PKIMaterialKind]*models.PKIMaterial
}

func (r *memPKIRepo) Load(_ context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.items[kind]
	if !ok {
		return nil, ca.ErrPKIRepoNotFound
	}
	return clonePKI(m), nil
}

func (r *memPKIRepo) Save(_ context.Context, m *models.PKIMaterial) error {
	if m == nil {
		return errors.New("catest: nil pki material")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[m.Kind] = clonePKI(m)
	return nil
}

func (r *memPKIRepo) LoadOrInsert(_ context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.items[kind]; ok {
		return clonePKI(existing), nil
	}
	fresh, err := generate()
	if err != nil {
		return nil, err
	}
	r.items[kind] = clonePKI(fresh)
	return fresh, nil
}

func clonePKI(m *models.PKIMaterial) *models.PKIMaterial {
	c := *m
	c.CertPEM = append([]byte(nil), m.CertPEM...)
	c.PrivateKey = append([]byte(nil), m.PrivateKey...)
	return &c
}
