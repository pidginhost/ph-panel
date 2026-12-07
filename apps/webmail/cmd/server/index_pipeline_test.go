package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/config"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

const indexPipelineTestKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
const rotatedIndexPipelineTestKey = "201f1e1d1c1b1a191817161514131211100f0e0d0c0b0a090807060504030201"

func mustIndexKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(indexPipelineTestKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

func mustIndexRotationKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(rotatedIndexPipelineTestKey, indexPipelineTestKey)
	if err != nil {
		panic(err)
	}
	return kr
}

func TestBuildIndexNodeDialerRejectsMissingMTLSOutsideTestMode(t *testing.T) {
	_, err := buildIndexNodeDialer(&fakeNodeEndpointDB{}, nil, false)
	require.ErrorContains(t, err, "requires agent mTLS config")
}

func TestBuildIndexPipelineConfigCarriesOperatorTuning(t *testing.T) {
	pool := &pgxpool.Pool{}
	dialer := &indexNodeDialer{testInsecure: true}
	cfg := &config.Config{
		IndexTailerPollInterval:    750 * time.Millisecond,
		IndexTailerSettleWindow:    0,
		IndexTailerSettleWindowSet: true,
		IndexTailerBatchSize:       250,
		IndexSnapshotPollInterval:  10 * time.Second,
		IndexSnapshotConcurrency:   6,
	}

	got := buildIndexPipelineConfig(pool, dialer, cfg)
	require.Same(t, pool, got.Pool)
	require.Same(t, dialer, got.NodeDialer)
	require.Equal(t, 750*time.Millisecond, got.TailerPollInterval)
	require.Zero(t, got.TailerSettleWindow)
	require.True(t, got.TailerSettleWindowSet)
	require.Equal(t, 250, got.TailerBatchSize)
	require.Equal(t, 10*time.Second, got.SnapshotPollInterval)
	require.Equal(t, 6, got.SnapshotConcurrency)
	require.NotNil(t, got.DropCounter)
}

func TestIndexNodeDialerUsesNodeAgentURLAndTLS(t *testing.T) {
	nodeID := uuid.MustParse("00000000-0000-0000-0000-0000000000a1")
	db := &fakeNodeEndpointDB{endpoint: "https://agent.example.org:9090"}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS13}

	nodeTLS, err := agentclient.NewNodeTLS(tlsCfg)
	require.NoError(t, err)

	var gotEndpoint string
	var gotOpts agentclient.DialOptions
	d := &indexNodeDialer{
		db:      db,
		nodeTLS: nodeTLS,
		dial: func(endpoint string, opts agentclient.DialOptions) (*agentclient.Client, error) {
			gotEndpoint = endpoint
			gotOpts = opts
			return nil, nil
		},
	}

	_, err = d.Dial(context.Background(), nodeID)
	require.NoError(t, err)
	require.Equal(t, nodeID, db.gotNodeID)
	require.Equal(t, "https://agent.example.org:9090", gotEndpoint)
	require.False(t, gotOpts.Insecure)
	require.NotNil(t, gotOpts.TLSConfig)
	require.NotSame(t, tlsCfg, gotOpts.TLSConfig)
	require.NoError(t, gotOpts.TLSConfig.VerifyConnection(tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: nodeID.String()}}},
	}))
	require.ErrorContains(t, gotOpts.TLSConfig.VerifyConnection(tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: "other-node"}}},
	}), "does not match node")
}

func TestIndexNodeDialerUsesTestInsecureOnlyWhenConfigured(t *testing.T) {
	nodeID := uuid.MustParse("00000000-0000-0000-0000-0000000000a2")
	db := &fakeNodeEndpointDB{endpoint: "127.0.0.1:9090"}

	var gotOpts agentclient.DialOptions
	d := &indexNodeDialer{
		db:           db,
		testInsecure: true,
		dial: func(_ string, opts agentclient.DialOptions) (*agentclient.Client, error) {
			gotOpts = opts
			return nil, nil
		},
	}

	_, err := d.Dial(context.Background(), nodeID)
	require.NoError(t, err)
	require.True(t, gotOpts.Insecure)
	require.Nil(t, gotOpts.TLSConfig)
}

func TestIndexNodeDialerRejectsMissingNodeEndpoint(t *testing.T) {
	nodeID := uuid.MustParse("00000000-0000-0000-0000-0000000000a3")
	d := &indexNodeDialer{
		db:           &fakeNodeEndpointDB{endpoint: "  "},
		testInsecure: true,
		dial: func(string, agentclient.DialOptions) (*agentclient.Client, error) {
			t.Fatal("dial should not be called for an empty endpoint")
			return nil, nil
		},
	}

	_, err := d.Dial(context.Background(), nodeID)
	require.ErrorContains(t, err, "empty agent_url")
}

func TestIndexNodeDialerReportsUnknownNode(t *testing.T) {
	nodeID := uuid.MustParse("00000000-0000-0000-0000-0000000000a4")
	d := &indexNodeDialer{
		db:           &fakeNodeEndpointDB{err: pgx.ErrNoRows},
		testInsecure: true,
	}

	_, err := d.Dial(context.Background(), nodeID)
	require.ErrorContains(t, err, "has no agent_url row")
}

func TestBuildAgentClientTLSConfigUsesPanelPKIAndChainOnlyAgentVerification(t *testing.T) {
	caKey, caCert, caPEM := testCA(t)
	panelCertPEM, panelKeyDER, _ := testSignedCert(t, caCert, caKey, "panel", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	_, _, agentCert := testSignedCert(t, caCert, caKey, "00000000-0000-0000-0000-0000000000b1", []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})

	panelKeyEnc, err := cryptobox.Encrypt(panelKeyDER, indexPipelineTestKey)
	require.NoError(t, err)

	tlsCfg, err := buildAgentClientTLSConfig(context.Background(), &fakePKIDB{
		rows: map[string]fakePKIRow{
			"ca_root":    {certPEM: caPEM},
			"panel_cert": {certPEM: panelCertPEM, keyEnc: panelKeyEnc},
		},
	}, mustIndexKeyring())
	require.NoError(t, err)

	require.Len(t, tlsCfg.Certificates, 1)
	require.NotNil(t, tlsCfg.RootCAs)
	require.Equal(t, uint16(tls.VersionTLS13), tlsCfg.MinVersion)
	require.True(t, tlsCfg.InsecureSkipVerify)
	require.Error(t, tlsCfg.VerifyConnection(tls.ConnectionState{}))
	require.NoError(t, tlsCfg.VerifyConnection(tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{agentCert},
	}))
}

func TestBuildAgentClientTLSConfigRequiresPanelCert(t *testing.T) {
	_, _, caPEM := testCA(t)
	_, err := buildAgentClientTLSConfig(context.Background(), &fakePKIDB{
		rows: map[string]fakePKIRow{
			"ca_root": {certPEM: caPEM},
		},
	}, mustIndexKeyring())
	require.ErrorContains(t, err, "panel_cert not found")
}

func TestBuildAgentClientTLSConfigDecryptsPreviousPanelKeyDuringRotation(t *testing.T) {
	caKey, caCert, caPEM := testCA(t)
	panelCertPEM, panelKeyDER, _ := testSignedCert(t, caCert, caKey, "panel", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

	panelKeyEnc, err := cryptobox.Encrypt(panelKeyDER, indexPipelineTestKey)
	require.NoError(t, err)

	tlsCfg, err := buildAgentClientTLSConfig(context.Background(), &fakePKIDB{
		rows: map[string]fakePKIRow{
			"ca_root":    {certPEM: caPEM},
			"panel_cert": {certPEM: panelCertPEM, keyEnc: panelKeyEnc},
		},
	}, mustIndexRotationKeyring())
	require.NoError(t, err)
	require.Len(t, tlsCfg.Certificates, 1)
	require.NotNil(t, tlsCfg.Certificates[0].PrivateKey)
}

type fakeNodeEndpointDB struct {
	endpoint  string
	err       error
	gotNodeID uuid.UUID
}

func (f *fakeNodeEndpointDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	if len(args) == 1 {
		if id, ok := args[0].(uuid.UUID); ok {
			f.gotNodeID = id
		}
	}
	return fakeNodeEndpointRow{endpoint: f.endpoint, err: f.err}
}

type fakeNodeEndpointRow struct {
	endpoint string
	err      error
}

func (r fakeNodeEndpointRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("fake row: got %d dests, want 1", len(dest))
	}
	ptr, ok := dest[0].(*string)
	if !ok {
		return fmt.Errorf("fake row: destination is %T, want *string", dest[0])
	}
	*ptr = r.endpoint
	return nil
}

type fakePKIDB struct {
	rows map[string]fakePKIRow
}

func (f *fakePKIDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	kind, _ := args[0].(string)
	row, ok := f.rows[kind]
	if !ok {
		return fakePKIRow{err: pgx.ErrNoRows}
	}
	return row
}

type fakePKIRow struct {
	certPEM []byte
	keyEnc  []byte
	err     error
}

func (r fakePKIRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 && len(dest) != 2 {
		return fmt.Errorf("fake pki row: got %d dests, want 1 or 2", len(dest))
	}
	switch certDest := dest[0].(type) {
	case *string:
		*certDest = string(r.certPEM)
	case *[]byte:
		*certDest = append([]byte(nil), r.certPEM...)
	default:
		return fmt.Errorf("fake pki row: cert destination is %T, want *string or *[]byte", dest[0])
	}
	if len(dest) == 2 {
		keyDest, ok := dest[1].(*[]byte)
		if !ok {
			return fmt.Errorf("fake pki row: key destination is %T, want *[]byte", dest[1])
		}
		*keyDest = append([]byte(nil), r.keyEnc...)
	}
	return nil
}

func testCA(t *testing.T) (*ecdsa.PrivateKey, *x509.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return key, cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func testSignedCert(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, usages []x509.ExtKeyUsage) ([]byte, []byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  usages,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), keyDER, cert
}
