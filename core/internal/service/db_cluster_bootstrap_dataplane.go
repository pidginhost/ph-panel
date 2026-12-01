package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// bootstrapAgentDialer returns a per-call agent client for a node. Satisfied by
// *ApplyChangePusher.
type bootstrapAgentDialer interface {
	FilesClient(ctx context.Context, nodeID uuid.UUID) (*FilesClient, error)
}

// EtcdBootstrapDialer delivers BootstrapCluster RPCs to member agents over the
// existing mTLS channel, satisfying etcdBootstrapPusher.
type EtcdBootstrapDialer struct {
	dialer bootstrapAgentDialer
}

// NewEtcdBootstrapDialer builds the dialer over an ApplyChangePusher.
func NewEtcdBootstrapDialer(dialer bootstrapAgentDialer) *EtcdBootstrapDialer {
	return &EtcdBootstrapDialer{dialer: dialer}
}

// PushEtcdBootstrap dials the member's agent and calls BootstrapCluster. The
// ClusterBootstrapService client is built on the same connection the rest of
// the agent RPCs use; the caller-supplied context bounds the call.
func (e *EtcdBootstrapDialer) PushEtcdBootstrap(ctx context.Context, nodeID uuid.UUID, req *agentv1.BootstrapClusterRequest) (*agentv1.BootstrapClusterResponse, error) {
	client, err := e.dialer.FilesClient(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("dial member agent %s: %w", nodeID, err)
	}
	defer func() { _ = client.Close() }()

	resp, err := agentv1.NewClusterBootstrapServiceClient(client.Conn()).BootstrapCluster(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("member agent %s returned an empty bootstrap response", nodeID)
	}
	return resp, nil
}
