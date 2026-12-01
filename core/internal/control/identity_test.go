package control

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"
)

func TestNodeIdentityUnaryInterceptor(t *testing.T) {
	nodeID := uuid.New()
	method := &grpc.UnaryServerInfo{FullMethod: "/panel.v1.ControlService/Heartbeat"}
	tests := []struct {
		name        string
		ctx         context.Context
		req         any
		wantCode    codes.Code
		wantHandled bool
	}{
		{
			name:        "matching certificate",
			ctx:         peerCtxForCN(t, nodeID.String()),
			req:         &panelv1.HeartbeatRequest{NodeId: nodeID.String()},
			wantCode:    codes.OK,
			wantHandled: true,
		},
		{
			name:     "different enrolled node",
			ctx:      peerCtxForCN(t, uuid.NewString()),
			req:      &panelv1.HeartbeatRequest{NodeId: nodeID.String()},
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "missing verified peer",
			ctx:      context.Background(),
			req:      &panelv1.HeartbeatRequest{NodeId: nodeID.String()},
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "missing node id",
			ctx:      peerCtxForCN(t, nodeID.String()),
			req:      &panelv1.HeartbeatRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "unexpected control request type",
			ctx:      peerCtxForCN(t, nodeID.String()),
			req:      struct{}{},
			wantCode: codes.Internal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handled := false
			interceptor := NodeIdentityUnaryInterceptor(silentLogger())
			resp, err := interceptor(tt.ctx, tt.req, method, func(context.Context, any) (any, error) {
				handled = true
				return "ok", nil
			})

			assert.Equal(t, tt.wantCode, status.Code(err))
			assert.Equal(t, tt.wantHandled, handled)
			if tt.wantHandled {
				require.NoError(t, err)
				assert.Equal(t, "ok", resp)
			}
		})
	}
}

func TestNodeIdentityUnaryInterceptorIgnoresOtherServices(t *testing.T) {
	handled := false
	resp, err := NodeIdentityUnaryInterceptor(silentLogger())(
		context.Background(),
		struct{}{},
		&grpc.UnaryServerInfo{FullMethod: "/other.Service/Method"},
		func(context.Context, any) (any, error) {
			handled = true
			return "ok", nil
		},
	)

	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, "ok", resp)
}
