package dbclusterboot

import (
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseLeaf(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	require.Equal(t, "CERTIFICATE", block.Type)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return cert
}

func verifyAgainstCA(t *testing.T, pki *EtcdPKI, leafPEM []byte, dnsName string) {
	t.Helper()
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(pki.CACertPEM))
	leaf := parseLeaf(t, leafPEM)
	_, err := leaf.Verify(x509.VerifyOptions{
		Roots:     roots,
		DNSName:   dnsName,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	})
	require.NoError(t, err)
}

func TestNewEtcdPKI(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)

	ca := parseLeaf(t, pki.CACertPEM)
	assert.True(t, ca.IsCA)
	assert.NotEmpty(t, pki.ClusterToken)
	assert.NotEmpty(t, pki.CAKeyPEM)
	assert.Empty(t, pki.Members)

	client := parseLeaf(t, pki.ClientCertPEM)
	assert.Equal(t, "root", client.Subject.CommonName)
	assert.Contains(t, client.ExtKeyUsage, x509.ExtKeyUsageClientAuth)
	assert.NotContains(t, client.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	assert.Empty(t, client.DNSNames)
	assert.Empty(t, client.IPAddresses)
	verifyAgainstCA(t, pki, pki.ClientCertPEM, "")

	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(pki.CACertPEM))
	_, err = client.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	require.Error(t, err)
}

func TestEnsureMember_IPHost(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)

	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	mem, ok := pki.Members["m1"]
	require.True(t, ok)

	leaf := parseLeaf(t, mem.ServerCertPEM)
	assert.Equal(t, "m1", leaf.Subject.CommonName)
	assert.Contains(t, leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	assert.Contains(t, leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth)

	var ips []string
	for _, ip := range leaf.IPAddresses {
		ips = append(ips, ip.String())
	}
	assert.Contains(t, ips, "10.0.0.1")
	assert.Contains(t, ips, "127.0.0.1")
	verifyAgainstCA(t, pki, mem.ServerCertPEM, "")

	// Verify the IP SAN is honoured.
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(pki.CACertPEM))
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	require.NoError(t, err)
	assert.NoError(t, leaf.VerifyHostname(net.ParseIP("10.0.0.1").String()))
}

func TestEnsureMember_DNSHost(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	require.NoError(t, pki.EnsureMember("m2", "node2.internal"))

	leaf := parseLeaf(t, pki.Members["m2"].ServerCertPEM)
	assert.Contains(t, leaf.DNSNames, "node2.internal")
	assert.Contains(t, leaf.DNSNames, "localhost")
	verifyAgainstCA(t, pki, pki.Members["m2"].ServerCertPEM, "node2.internal")
}

func TestEnsureMember_IdempotentForSameAdvertiseHost(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	first := pki.Members["m1"].ServerCertPEM

	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	assert.Equal(t, string(first), string(pki.Members["m1"].ServerCertPEM),
		"existing member cert must not be re-minted when it still matches")
}

func TestEnsureMember_ReissuesWhenAdvertiseHostChanges(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	first := pki.Members["m1"].ServerCertPEM

	require.NoError(t, pki.EnsureMember("m1", "10.0.0.9"))
	next := pki.Members["m1"].ServerCertPEM
	require.NotEqual(t, string(first), string(next))

	leaf := parseLeaf(t, next)
	assert.NoError(t, leaf.VerifyHostname("10.0.0.9"))
	assert.Error(t, leaf.VerifyHostname("10.0.0.1"))
}

func TestEnsureMember_ReissuesWhenPersistedCertBelongsToDifferentMember(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	require.NoError(t, pki.EnsureMember("m2", "10.0.0.1"))
	pki.Members["m1"] = pki.Members["m2"]
	wrong := pki.Members["m1"].ServerCertPEM

	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	next := pki.Members["m1"].ServerCertPEM
	require.NotEqual(t, string(wrong), string(next))

	leaf := parseLeaf(t, next)
	assert.Equal(t, "m1", leaf.Subject.CommonName)
	assert.NoError(t, leaf.VerifyHostname("10.0.0.1"))
}

func TestEnsureMember_Validation(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	assert.Error(t, pki.EnsureMember("", "10.0.0.1"))
	assert.Error(t, pki.EnsureMember("m1", ""))
}

func TestEnsureMember_AddedMemberSharesCA(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	require.NoError(t, pki.EnsureMember("m1", "10.0.0.1"))
	require.NoError(t, pki.EnsureMember("m2", "10.0.0.2"))

	// A member added later is signed by the same CA as the first.
	verifyAgainstCA(t, pki, pki.Members["m1"].ServerCertPEM, "")
	verifyAgainstCA(t, pki, pki.Members["m2"].ServerCertPEM, "")
}

func TestEnsureMember_RejectsInvalidPersistedCA(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	pki.CACertPEM = pki.ClientCertPEM

	err = pki.EnsureMember("m1", "10.0.0.1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "certificate authority")
}

func TestEnsureMember_RejectsMismatchedPersistedCAKey(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	otherPKI, err := NewEtcdPKI()
	require.NoError(t, err)
	pki.CAKeyPEM = otherPKI.CAKeyPEM

	err = pki.EnsureMember("m1", "10.0.0.1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match")
}

func TestEnsureMember_RejectsExpiredPersistedCA(t *testing.T) {
	pki, err := NewEtcdPKI()
	require.NoError(t, err)
	caKey, err := parseECDSAKeyPEM(pki.CAKeyPEM)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "expired etcd ca"},
		NotBefore:             time.Now().Add(-2 * time.Hour),
		NotAfter:              time.Now().Add(-time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	pki.CACertPEM = encodeCertPEM(der)

	err = pki.EnsureMember("m1", "10.0.0.1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not currently valid")
}

func TestRandomSerialIsPositive(t *testing.T) {
	serial, err := randomSerial()
	require.NoError(t, err)
	require.Positive(t, serial.Sign())
}
