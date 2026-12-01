// Package dbclusterboot mints the cluster-wide secrets the panel seals into
// db_clusters.credentials_enc and distributes to member agents during
// PostgreSQL HA cluster bootstrap. F1 covers the etcd quorum: a dedicated
// per-cluster etcd CA, one serving/peer certificate per member, and a shared
// CN=root client certificate, so etcd runs with mutual TLS on both its peer
// and client ports. The panel mints this material but only relays it sealed;
// it never persists key material unencrypted.
package dbclusterboot

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"time"
)

const (
	caValidity        = 10 * 365 * 24 * time.Hour
	leafValidity      = 10 * 365 * 24 * time.Hour
	clockSkewGrace    = 5 * time.Minute
	clusterTokenBytes = 16
	rootCommonName    = "root"
)

var (
	memberKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	clientKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
)

// MemberPKI is one etcd member's serving/peer certificate and key (PEM).
type MemberPKI struct {
	ServerCertPEM []byte `json:"server_cert"`
	ServerKeyPEM  []byte `json:"server_key"`
}

// EtcdPKI is the sealed cluster secret bundle for the etcd ring. The CA key
// is retained so a member added after the first bootstrap can be issued a
// certificate under the same CA without rotating the whole ring; the bundle
// is only ever held encrypted at rest.
type EtcdPKI struct {
	CACertPEM     []byte               `json:"ca_cert"`
	CAKeyPEM      []byte               `json:"ca_key"`
	ClusterToken  string               `json:"cluster_token"`
	ClientCertPEM []byte               `json:"client_cert"`
	ClientKeyPEM  []byte               `json:"client_key"`
	Members       map[string]MemberPKI `json:"members"`
}

// NewEtcdPKI mints a fresh etcd CA, a random cluster token, and the shared
// CN=root client certificate used by etcdctl and Patroni.
func NewEtcdPKI() (*EtcdPKI, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate etcd ca key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().Add(-clockSkewGrace)
	caTemplate := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "phpanel etcd cluster CA"},
		NotBefore:             now,
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create etcd ca cert: %w", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("parse etcd ca cert: %w", err)
	}
	caCertPEM := encodeCertPEM(caDER)
	caKeyPEM, err := encodeKeyPEM(caKey)
	if err != nil {
		return nil, err
	}

	token := make([]byte, clusterTokenBytes)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("mint etcd cluster token: %w", err)
	}

	clientCertPEM, clientKeyPEM, err := signLeaf(caCert, caKey, rootCommonName, nil, clientKeyUsage, false)
	if err != nil {
		return nil, fmt.Errorf("mint etcd client cert: %w", err)
	}

	return &EtcdPKI{
		CACertPEM:     caCertPEM,
		CAKeyPEM:      caKeyPEM,
		ClusterToken:  hex.EncodeToString(token),
		ClientCertPEM: clientCertPEM,
		ClientKeyPEM:  clientKeyPEM,
		Members:       map[string]MemberPKI{},
	}, nil
}

// EnsureMember mints a serving/peer certificate for the named member with
// the given advertise host in its SANs, plus loopback for local etcdctl. It
// is idempotent while the existing certificate still matches that host, so
// re-bootstrap does not churn the ring unless the member's address changed.
func (p *EtcdPKI) EnsureMember(name, host string) error {
	if name == "" {
		return fmt.Errorf("etcd member name is required")
	}
	if host == "" {
		return fmt.Errorf("etcd member %q: advertise host is required", name)
	}
	if p.Members == nil {
		p.Members = map[string]MemberPKI{}
	}
	caCert, caKey, err := p.parseCA()
	if err != nil {
		return err
	}
	if member, ok := p.Members[name]; ok && memberCertificateMatches(caCert, member, name, host) {
		return nil
	}
	certPEM, keyPEM, err := signLeaf(caCert, caKey, name, []string{host}, memberKeyUsage, true)
	if err != nil {
		return fmt.Errorf("mint etcd member %q cert: %w", name, err)
	}
	p.Members[name] = MemberPKI{ServerCertPEM: certPEM, ServerKeyPEM: keyPEM}
	return nil
}

func (p *EtcdPKI) parseCA() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certBlock, _ := pem.Decode(p.CACertPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" {
		return nil, nil, fmt.Errorf("etcd ca cert is not valid PEM")
	}
	caCert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse etcd ca cert: %w", err)
	}
	if !caCert.IsCA || !caCert.BasicConstraintsValid || caCert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, nil, fmt.Errorf("etcd ca cert is not a certificate authority")
	}
	now := time.Now()
	if now.Before(caCert.NotBefore) || now.After(caCert.NotAfter) {
		return nil, nil, fmt.Errorf("etcd ca cert is not currently valid")
	}
	keyBlock, _ := pem.Decode(p.CAKeyPEM)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		return nil, nil, fmt.Errorf("etcd ca key is not valid PEM")
	}
	anyKey, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse etcd ca key: %w", err)
	}
	caKey, ok := anyKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("etcd ca key is not ECDSA")
	}
	if !caKey.PublicKey.Equal(caCert.PublicKey) {
		return nil, nil, fmt.Errorf("etcd ca key does not match cert")
	}
	if err := caCert.CheckSignatureFrom(caCert); err != nil {
		return nil, nil, fmt.Errorf("verify etcd ca cert: %w", err)
	}
	return caCert, caKey, nil
}

func memberCertificateMatches(caCert *x509.Certificate, member MemberPKI, name, host string) bool {
	cert, err := parseCertificatePEM(member.ServerCertPEM)
	if err != nil {
		return false
	}
	if cert.Subject.CommonName != name {
		return false
	}
	key, err := parseECDSAKeyPEM(member.ServerKeyPEM)
	if err != nil {
		return false
	}
	publicKey, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !publicKey.Equal(&key.PublicKey) {
		return false
	}
	if !hasAllKeyUsages(cert, memberKeyUsage) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     roots,
		DNSName:   host,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return false
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return false
	}
	return true
}

func parseCertificatePEM(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("certificate is not valid PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse certificate: %w", err)
	}
	return cert, nil
}

func parseECDSAKeyPEM(keyPEM []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("private key is not valid PEM")
	}
	anyKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := anyKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key is not ECDSA")
	}
	return key, nil
}

func hasAllKeyUsages(cert *x509.Certificate, usages []x509.ExtKeyUsage) bool {
	for _, usage := range usages {
		found := false
		for _, certUsage := range cert.ExtKeyUsage {
			if certUsage == usage {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// signLeaf issues a leaf cert under the CA. host entries that parse as IPs
// become IP SANs (plus loopback when requested); otherwise they become DNS
// SANs (plus localhost when requested).
func signLeaf(caCert *x509.Certificate, caKey *ecdsa.PrivateKey, commonName string, hosts []string, keyUsage []x509.ExtKeyUsage, withLoopback bool) ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().Add(-clockSkewGrace)
	notAfter := now.Add(leafValidity)
	if notAfter.After(caCert.NotAfter) {
		notAfter = caCert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    now,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  append([]x509.ExtKeyUsage(nil), keyUsage...),
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	if withLoopback {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.IPv4(127, 0, 0, 1), net.IPv6loopback)
		tmpl.DNSNames = append(tmpl.DNSNames, "localhost")
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("create certificate: %w", err)
	}
	keyPEM, err := encodeKeyPEM(key)
	if err != nil {
		return nil, nil, err
	}
	return encodeCertPEM(der), keyPEM, nil
}

func encodeCertPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func encodeKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	limit.Sub(limit, big.NewInt(1))
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	serial.Add(serial, big.NewInt(1))
	return serial, nil
}
