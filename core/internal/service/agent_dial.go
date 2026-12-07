package service

import (
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// AgentDialer opens a client to the agent of nodeID, reachable at
// endpoint (the node's agent_url). The node id is part of the call
// because an address says nothing about who answers at it: the
// production dialer only completes the handshake with that node's leaf.
type AgentDialer func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error)

// newAgentDialer returns the production dialer. With nodeTLS set, every
// dial is mTLS pinned to the node being dialed. A nil nodeTLS dials in
// plaintext, which only HTTP-only deployments and bufconn fixtures use.
func newAgentDialer(nodeTLS *agentclient.NodeTLS) AgentDialer {
	return func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		if nodeTLS != nil {
			return agentclient.Dial(endpoint, agentclient.DialOptions{TLSConfig: nodeTLS.ForNode(nodeID.String())})
		}
		return agentclient.Dial(endpoint, agentclient.DialOptions{Insecure: true})
	}
}
