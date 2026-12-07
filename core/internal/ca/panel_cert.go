package ca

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
	"fmt"
	"net"
	"sort"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// panelCertRenewWindow controls how close to expiry the panel's leaf cert
// is before EnsurePanelCert re-issues it. A quarter-life window means a
// panel that restarts at least once every 3 months picks up rotation
// automatically without the cert ever running out.
const panelCertRenewWindow = 3 * 30 * 24 * time.Hour // ~3 months

// PanelCertSANs carries the extra identities an agent may dial the panel
// under. DNSNames covers names (e.g. "panel.example.com"); IPAddresses
// covers bare-IP dials. "phpanel-core" is always added as a DNS SAN so
// in-cluster callers that default to it keep working.
type PanelCertSANs struct {
	DNSNames    []string
	IPAddresses []net.IP
}

// EnsurePanelCert returns a tls.Certificate wrapping the panel's own leaf
// (client+server auth), generating and storing one if none exists, the
// stored one is within its renewal window, or the stored one's SAN set
// does not cover the requested sans. Callers pass the set of identities
// the agents will connect under — the TLS handshake fails with a
// ServerName mismatch otherwise.
//
// The returned cert's chain is [leafDER, caDER] — the bootstrap dial uses
// that shape so the agent can extract the CA from PeerCertificates[last].
func (m *Manager) EnsurePanelCert(ctx context.Context, sans PanelCertSANs) (*tls.Certificate, error) {
	want := normalizeSANs(sans)

	pki, err := m.repo.Load(ctx, models.PKIKindPanelCert)
	if err != nil && !errors.Is(err, ErrPKIRepoNotFound) {
		return nil, fmt.Errorf("ca: load panel cert: %w", err)
	}

	if pki != nil && time.Until(pki.NotAfter) > panelCertRenewWindow {
		leaf, perr := parseLeaf(pki.CertPEM)
		if perr == nil && storedCertCoversSANs(leaf, want) {
			return m.assemblePanelTLS(pki)
		}
		// Stored cert is still valid by date but missing a SAN we now
		// require — reissue.
	}
	return m.issuePanelCert(ctx, want)
}

// issuePanelCert generates a fresh ECDSA-P256 key, issues a 1-year leaf
// signed by the root CA, persists it, and returns the ready-to-use
// tls.Certificate.
func (m *Manager) issuePanelCert(ctx context.Context, sans PanelCertSANs) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ca: generate panel key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	notAfter := now.AddDate(1, 0, 0)
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "phpanel-core"},
		DNSNames:     sans.DNSNames,
		IPAddresses:  sans.IPAddresses,
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, m.cert, &key.PublicKey, m.key)
	if err != nil {
		return nil, fmt.Errorf("ca: create panel cert: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("ca: marshal panel key: %w", err)
	}

	stored := &models.PKIMaterial{
		Kind:       models.PKIKindPanelCert,
		CertPEM:    certPEM,
		PrivateKey: keyDER,
		NotBefore:  template.NotBefore,
		NotAfter:   template.NotAfter,
	}
	if err := m.repo.Save(ctx, stored); err != nil {
		return nil, err
	}
	return m.assemblePanelTLS(stored)
}

// SplitSANs partitions a free-form address list (DNS names + literal
// IPs, optionally with :port) into the structured PanelCertSANs the
// panel-cert helpers expect. Anything net.ParseIP recognises (after
// stripping a trailing :port) becomes an IP SAN; the rest becomes a
// DNS SAN. Empty strings and duplicates are dropped inside
// normalizeSANs at the EnsurePanelCert call.
func SplitSANs(addrs []string) PanelCertSANs {
	var out PanelCertSANs
	for _, a := range addrs {
		host := stripPort(a)
		if ip := net.ParseIP(host); ip != nil {
			out.IPAddresses = append(out.IPAddresses, ip)
			continue
		}
		out.DNSNames = append(out.DNSNames, host)
	}
	return out
}

// stripPort removes a trailing :port from a "host[:port]" SAN entry.
// Operators commonly set PHPANEL_GRPC_SERVER_ADDRS to "host:9090"; the
// CA helpers expect bare hosts because port is not part of the X.509
// SAN. net.SplitHostPort handles bracketed IPv6 ("[::1]:9090") too.
// On parse failure (no port, or bare IPv6 without brackets) the input
// is returned unchanged so callers see the original string.
func stripPort(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// AgentNodeTLS returns the client mTLS material the panel uses when
// dialing an already-bootstrapped agent's gRPC server. The agent's
// server requires a CA-signed client cert (the panel's leaf) and
// presents its own CA-signed leaf for the panel to verify against the
// same root.
//
// Agent leaf certs name the node in CN=node_id. They carry no IP SAN,
// and their optional bootstrap DNS SAN comes from the node record.
// Renewed leaves carry no SAN, so Go's hostname check is replaced with
// a chain check against the panel CA in VerifyConnection.
// A chain check alone accepts every enrolled agent, and any node's root
// can read its own agent key. The returned NodeTLS only hands out configs that
// also require the leaf CN to be the node being dialed.
//
// sans must cover the addresses the panel will be dialed at by
// agents -- same set passed to EnsurePanelCert at server-init.
// Reusing the panel's existing leaf cert (rather than minting a
// separate client-only cert) keeps the fleet on a single rotating
// cert per panel.
//
// Callers that don't yet have a panel cert (HTTP-only deployments
// where caMgr is nil) must not reach this method; the pusher's
// dialer falls back to plaintext when caMgr is nil for backward
// compat.
func (m *Manager) AgentNodeTLS(ctx context.Context, sans PanelCertSANs) (*agentclient.NodeTLS, error) {
	leaf, err := m.EnsurePanelCert(ctx, sans)
	if err != nil {
		return nil, fmt.Errorf("ca: ensure panel cert for client TLS: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(m.cert)
	base := &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		RootCAs:      roots,
		MinVersion:   tls.VersionTLS13,
		// Disable Go's default hostname check; we replace it with
		// chain-only verification below, and NodeTLS.ForNode adds the
		// node pin on top of it.
		// #nosec G402 -- intentional: hostname check is replaced by VerifyConnection below, which does full chain validation against the panel's CA pool
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("ca: agent presented no certificate")
			}
			opts := x509.VerifyOptions{
				Roots:         roots,
				Intermediates: x509.NewCertPool(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			for _, c := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(c)
			}
			if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
				return fmt.Errorf("ca: verify agent cert chain: %w", err)
			}
			return nil
		},
	}
	nodes, err := agentclient.NewNodeTLS(base)
	if err != nil {
		return nil, fmt.Errorf("ca: agent client TLS: %w", err)
	}
	return nodes, nil
}

func (m *Manager) assemblePanelTLS(pki *models.PKIMaterial) (*tls.Certificate, error) {
	block, _ := pem.Decode(pki.CertPEM)
	if block == nil {
		return nil, errors.New("ca: stored panel cert is not valid PEM")
	}
	anyKey, err := x509.ParsePKCS8PrivateKey(pki.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("ca: parse panel key: %w", err)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("ca: parse panel leaf: %w", err)
	}
	return &tls.Certificate{
		// [leafDER, caDER] — agent bootstrap reads PeerCertificates[last]
		// and verifies its fingerprint, so the CA must be in the chain.
		Certificate: [][]byte{block.Bytes, m.certDER},
		PrivateKey:  anyKey,
		Leaf:        leaf,
	}, nil
}

// normalizeSANs returns the requested SAN set with "phpanel-core" always
// present as a DNS name and duplicates collapsed. The sort is for
// determinism in storedCertCoversSANs comparisons.
func normalizeSANs(in PanelCertSANs) PanelCertSANs {
	dnsSet := map[string]struct{}{"phpanel-core": {}}
	for _, n := range in.DNSNames {
		if n != "" {
			dnsSet[n] = struct{}{}
		}
	}
	dns := make([]string, 0, len(dnsSet))
	for n := range dnsSet {
		dns = append(dns, n)
	}
	sort.Strings(dns)

	ipSet := map[string]net.IP{}
	for _, ip := range in.IPAddresses {
		if ip != nil {
			ipSet[ip.String()] = ip
		}
	}
	ips := make([]net.IP, 0, len(ipSet))
	keys := make([]string, 0, len(ipSet))
	for k := range ipSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ips = append(ips, ipSet[k])
	}
	return PanelCertSANs{DNSNames: dns, IPAddresses: ips}
}

// storedCertCoversSANs returns true when the on-disk panel cert already
// contains every DNS name and every IP in want. It's a subset check, not
// an equality check: a cert can carry extra SANs from a previous config
// without needing to be reissued.
func storedCertCoversSANs(cert *x509.Certificate, want PanelCertSANs) bool {
	have := map[string]struct{}{}
	for _, n := range cert.DNSNames {
		have[n] = struct{}{}
	}
	for _, n := range want.DNSNames {
		if _, ok := have[n]; !ok {
			return false
		}
	}
	haveIP := map[string]struct{}{}
	for _, ip := range cert.IPAddresses {
		haveIP[ip.String()] = struct{}{}
	}
	for _, ip := range want.IPAddresses {
		if _, ok := haveIP[ip.String()]; !ok {
			return false
		}
	}
	return true
}

func parseLeaf(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, errors.New("not valid PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}
