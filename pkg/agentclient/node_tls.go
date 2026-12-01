package agentclient

import (
	"crypto/tls"
	"errors"
	"fmt"
)

// NodeTLS is the panel's client mTLS material for dialing agents.
//
// An agent's leaf names its node in the Subject CommonName. It carries
// no IP SAN. Its optional bootstrap DNS SAN comes from the node record;
// renewed leaves carry none. The panel therefore replaces the hostname
// check with a chain check against its CA. That check alone accepts
// the leaf of every enrolled agent: whoever answers at a node's
// agent_url with any valid agent leaf would receive that node's
// pushes. NodeTLS never hands out its base config, only per-node
// copies that also pin the leaf's CommonName to the node being dialed.
type NodeTLS struct {
	base *tls.Config
}

// NewNodeTLS wraps base, which must verify the agent's chain itself:
// either through the standard verifier, or, when InsecureSkipVerify
// turns that off, through VerifyConnection or VerifyPeerCertificate.
func NewNodeTLS(base *tls.Config) (*NodeTLS, error) {
	if base == nil {
		return nil, errors.New("agentclient: node TLS needs a base config")
	}
	if base.InsecureSkipVerify && base.VerifyConnection == nil && base.VerifyPeerCertificate == nil {
		return nil, errors.New("agentclient: node TLS base skips certificate verification without replacing it")
	}
	return &NodeTLS{base: base.Clone()}, nil
}

// ForNode returns a fresh config for dialing nodeID's agent. The
// handshake runs the base verification first, then requires the leaf's
// CommonName to be nodeID, including on resumed sessions.
func (n *NodeTLS) ForNode(nodeID string) *tls.Config {
	cfg := n.base.Clone()
	verify := cfg.VerifyConnection
	verifyPeer := cfg.VerifyPeerCertificate
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		// Go skips VerifyPeerCertificate on resumed sessions. A cached
		// ticket must not bypass the base config's current trust policy.
		if cs.DidResume && verifyPeer != nil {
			rawCerts := make([][]byte, len(cs.PeerCertificates))
			for i, cert := range cs.PeerCertificates {
				rawCerts[i] = cert.Raw
			}
			if err := verifyPeer(rawCerts, cs.VerifiedChains); err != nil {
				return err
			}
		}
		if verify != nil {
			if err := verify(cs); err != nil {
				return err
			}
		}
		if nodeID == "" {
			return errors.New("agentclient: dial has no node id to verify the agent against")
		}
		if len(cs.PeerCertificates) == 0 {
			return errors.New("agentclient: agent presented no certificate")
		}
		if got := cs.PeerCertificates[0].Subject.CommonName; got != nodeID {
			return fmt.Errorf("agentclient: agent cert CN %q does not match node %s", got, nodeID)
		}
		return nil
	}
	return cfg
}
