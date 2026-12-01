package control

import (
	"context"
	"log/slog"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const controlServiceMethodPrefix = "/panel.v1.ControlService/"

type nodeIDRequest interface {
	GetNodeId() string
}

// NodeIdentityUnaryInterceptor binds every ControlService request's node_id
// to the verified mTLS leaf certificate. Chain verification proves that a
// caller is an enrolled agent; this check prevents one compromised agent
// from overwriting another node's heartbeat, capabilities, or events.
func NodeIdentityUnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !strings.HasPrefix(info.FullMethod, controlServiceMethodPrefix) {
			return handler(ctx, req)
		}
		nodeReq, ok := req.(nodeIDRequest)
		if !ok {
			return nil, status.Error(codes.Internal, "control request does not carry node_id")
		}
		nodeID, err := parseNodeID(nodeReq.GetNodeId())
		if err != nil {
			return nil, err
		}
		peerCN, err := peerCommonName(ctx)
		if err != nil {
			return nil, err
		}
		if peerCN != nodeID.String() {
			logger.Warn("control request peer CN / node_id mismatch",
				"method", info.FullMethod,
				"peer_cn", peerCN,
				"body_node_id", nodeID,
			)
			return nil, status.Errorf(codes.PermissionDenied,
				"peer cert CN %q does not match body node_id %s", peerCN, nodeID)
		}
		return handler(ctx, req)
	}
}
