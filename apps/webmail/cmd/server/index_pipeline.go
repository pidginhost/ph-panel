package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/config"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/index"
	wmmetrics "github.com/pidginhost/ph-panel/apps/webmail/internal/metrics"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

type nodeEndpointQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type pkiMaterialQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type indexNodeDialer struct {
	db           nodeEndpointQueryer
	nodeTLS      *agentclient.NodeTLS
	testInsecure bool
	dial         func(string, agentclient.DialOptions) (*agentclient.Client, error)
}

// buildIndexNodeDialer returns the production snapshot NodeDialer.
// It resolves each pending-resync row's node_id to nodes.agent_url
// and dials that agent with the panel's mTLS client certificate. The
// testInsecure path exists only for local bufconn/plaintext tests.
func buildIndexNodeDialer(db nodeEndpointQueryer, tlsCfg *tls.Config, testInsecure bool) (index.NodeDialer, error) {
	if db == nil {
		return nil, errors.New("webmail: index node dialer requires database")
	}
	if tlsCfg == nil && !testInsecure {
		return nil, errors.New("webmail: index node dialer requires agent mTLS config")
	}
	var nodeTLS *agentclient.NodeTLS
	if tlsCfg != nil {
		var err error
		if nodeTLS, err = agentclient.NewNodeTLS(tlsCfg); err != nil {
			return nil, fmt.Errorf("webmail: index node dialer: %w", err)
		}
	}
	return &indexNodeDialer{
		db:           db,
		nodeTLS:      nodeTLS,
		testInsecure: testInsecure,
		dial:         agentclient.Dial,
	}, nil
}

func buildIndexPipelineConfig(pool *pgxpool.Pool, dialer index.NodeDialer, cfg *config.Config) index.PipelineConfig {
	return index.PipelineConfig{
		Pool:                  pool,
		NodeDialer:            dialer,
		TailerPollInterval:    cfg.IndexTailerPollInterval,
		TailerSettleWindow:    cfg.IndexTailerSettleWindow,
		TailerSettleWindowSet: cfg.IndexTailerSettleWindowSet,
		TailerBatchSize:       cfg.IndexTailerBatchSize,
		SnapshotPollInterval:  cfg.IndexSnapshotPollInterval,
		SnapshotConcurrency:   cfg.IndexSnapshotConcurrency,
		DropCounter:           wmmetrics.IncDrop,
	}
}

func (d *indexNodeDialer) Dial(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error) {
	if d == nil || d.db == nil {
		return nil, errors.New("webmail: index node dialer not initialised")
	}
	if nodeID == uuid.Nil {
		return nil, errors.New("webmail: index node dialer requires node_id")
	}
	var endpoint string
	if err := d.db.QueryRow(ctx, `SELECT agent_url FROM nodes WHERE id = $1`, nodeID).Scan(&endpoint); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("webmail: node %s has no agent_url row", nodeID)
		}
		return nil, fmt.Errorf("webmail: lookup agent_url for node %s: %w", nodeID, err)
	}
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("webmail: node %s has empty agent_url", nodeID)
	}
	dial := d.dial
	if dial == nil {
		dial = agentclient.Dial
	}
	if d.nodeTLS != nil {
		return dial(endpoint, agentclient.DialOptions{TLSConfig: d.nodeTLS.ForNode(nodeID.String())})
	}
	if d.testInsecure {
		return dial(endpoint, agentclient.DialOptions{Insecure: true})
	}
	return nil, errors.New("webmail: index node dialer requires agent mTLS config")
}

func buildAgentClientTLSConfig(ctx context.Context, db pkiMaterialQueryer, keyring *cryptobox.Keyring) (*tls.Config, error) {
	if db == nil {
		return nil, errors.New("webmail: agent grpc tls requires database")
	}
	caCertPEM, err := loadPKICert(ctx, db, "ca_root")
	if err != nil {
		return nil, err
	}
	panelCertPEM, panelKeyDER, err := loadPKIKeyPair(ctx, db, "panel_cert", keyring)
	if err != nil {
		return nil, err
	}

	roots := x509.NewCertPool()
	caCert, err := parseSingleCertPEM(caCertPEM, "ca_root")
	if err != nil {
		return nil, err
	}
	roots.AddCert(caCert)

	leaf, err := tlsCertificateFromPKCS8(panelCertPEM, panelKeyDER)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		Certificates: []tls.Certificate{leaf},
		RootCAs:      roots,
		MinVersion:   tls.VersionTLS13,
		// Agent leaf certs identify nodes by CN, not by DNS/IP SAN.
		// VerifyConnection below replaces the default hostname check
		// with chain validation against the panel CA; the per-node
		// dialer wraps this with a CN check against node_id.
		// #nosec G402 -- chain verification is performed in VerifyConnection against roots
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("webmail: agent presented no certificate")
			}
			opts := x509.VerifyOptions{
				Roots:         roots,
				Intermediates: x509.NewCertPool(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			for _, cert := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(cert)
			}
			if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
				return fmt.Errorf("webmail: verify agent cert chain: %w", err)
			}
			return nil
		},
	}, nil
}

func loadPKICert(ctx context.Context, db pkiMaterialQueryer, kind string) ([]byte, error) {
	var certPEM string
	err := db.QueryRow(ctx, `SELECT cert_pem FROM pki_material WHERE kind = $1`, kind).Scan(&certPEM)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("webmail: pki material %s not found", kind)
		}
		return nil, fmt.Errorf("webmail: load pki material %s: %w", kind, err)
	}
	return []byte(certPEM), nil
}

func loadPKIKeyPair(ctx context.Context, db pkiMaterialQueryer, kind string, keyring *cryptobox.Keyring) ([]byte, []byte, error) {
	var (
		certPEM string
		keyEnc  []byte
	)
	err := db.QueryRow(ctx, `SELECT cert_pem, private_key_encrypted FROM pki_material WHERE kind = $1`, kind).Scan(&certPEM, &keyEnc)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("webmail: pki material %s not found", kind)
		}
		return nil, nil, fmt.Errorf("webmail: load pki material %s: %w", kind, err)
	}
	keyDER, err := keyring.Decrypt(keyEnc)
	if err != nil {
		return nil, nil, fmt.Errorf("webmail: decrypt pki material %s: %w", kind, err)
	}
	return []byte(certPEM), keyDER, nil
}

func tlsCertificateFromPKCS8(certPEM, keyDER []byte) (tls.Certificate, error) {
	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil {
		return tls.Certificate{}, errors.New("webmail: panel cert is not valid PEM")
	}
	privateKey, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("webmail: parse panel private key: %w", err)
	}
	leaf, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("webmail: parse panel cert: %w", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{certBlock.Bytes},
		PrivateKey:  privateKey,
		Leaf:        leaf,
	}, nil
}

func parseSingleCertPEM(certPEM []byte, label string) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, fmt.Errorf("webmail: %s cert is not valid PEM", label)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("webmail: parse %s cert: %w", label, err)
	}
	return cert, nil
}
