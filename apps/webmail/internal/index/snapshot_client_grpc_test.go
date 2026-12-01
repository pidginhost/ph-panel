package index

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

type testDAVSnapshotServer struct {
	agentv1.UnimplementedAgentDAVServiceServer

	mu       sync.Mutex
	requests []*agentv1.SnapshotRequest
	records  []*agentv1.SnapshotRecord
	err      error
}

func (s *testDAVSnapshotServer) Snapshot(req *agentv1.SnapshotRequest, stream grpc.ServerStreamingServer[agentv1.SnapshotRecord]) error {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	records := append([]*agentv1.SnapshotRecord(nil), s.records...)
	err := s.err
	s.mu.Unlock()

	for _, rec := range records {
		if sendErr := stream.Send(rec); sendErr != nil {
			return sendErr
		}
	}
	return err
}

func (s *testDAVSnapshotServer) seenRequests() []*agentv1.SnapshotRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.SnapshotRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

func startGRPCSnapshotAgent(t *testing.T, dav *testDAVSnapshotServer) (*agentclient.Client, *grpc.ClientConn) {
	t.Helper()

	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterAgentDAVServiceServer(srv, dav)

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = srv.Serve(lis)
	}()

	client, err := agentclient.Dial("passthrough:///bufnet", agentclient.DialOptions{
		Insecure: true,
		Extra: []grpc.DialOption{
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
		},
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = client.Close()
		srv.Stop()
		_ = lis.Close()
		<-serverDone
	})
	return client, client.Conn()
}

func TestGRPCSnapshotClientStreamsRecordsAndClosesConnection(t *testing.T) {
	t.Parallel()

	nodeID := uuid.MustParse("00000000-0000-0000-0000-00000000a001")
	occurredAt := time.Date(2026, 5, 26, 10, 30, 0, 0, time.UTC)
	dav := &testDAVSnapshotServer{records: []*agentv1.SnapshotRecord{{
		Kind:       agentv1.SnapshotKind_SNAPSHOT_KIND_CONTACT,
		Seq:        42,
		OccurredAt: timestamppb.New(occurredAt),
		Metadata: map[string]string{
			"tenant_id":        "tenant-a",
			"addressbook_slug": "contacts",
			"uid":              "uid-42",
		},
	}}}
	agent, conn := startGRPCSnapshotAgent(t, dav)

	client, err := NewGRPCSnapshotClient(nodeID, NodeDialerFunc(func(_ context.Context, got uuid.UUID) (*agentclient.Client, error) {
		require.Equal(t, nodeID, got)
		return agent, nil
	}))
	require.NoError(t, err)

	stream, err := client.Snapshot(t.Context(), &SnapshotRequest{
		TenantID:       "tenant-a",
		MailboxAddress: "alice@example.org",
		Kind:           SnapshotKindContact,
		SinceSeq:       7,
	})
	require.NoError(t, err)

	rec, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, SnapshotKindContact, rec.Kind)
	require.Equal(t, uint64(42), rec.Seq)
	require.Equal(t, occurredAt, rec.OccurredAt)
	require.Equal(t, "uid-42", rec.Metadata["uid"])

	_, err = stream.Recv()
	require.ErrorIs(t, err, io.EOF)
	require.Eventually(t, func() bool {
		return conn.GetState() == connectivity.Shutdown
	}, time.Second, 10*time.Millisecond)

	requests := dav.seenRequests()
	require.Len(t, requests, 1)
	require.Equal(t, "tenant-a", requests[0].GetTenantId())
	require.Equal(t, "alice@example.org", requests[0].GetMailboxAddress())
	require.Equal(t, agentv1.SnapshotKind_SNAPSHOT_KIND_CONTACT, requests[0].GetKind())
	require.Equal(t, uint64(7), requests[0].GetSinceSeq())
}

func TestGRPCSnapshotClientRejectsUnsupportedKindBeforeDial(t *testing.T) {
	t.Parallel()

	dialed := false
	client, err := NewGRPCSnapshotClient(uuid.MustParse("00000000-0000-0000-0000-00000000a002"), NodeDialerFunc(func(context.Context, uuid.UUID) (*agentclient.Client, error) {
		dialed = true
		return nil, errors.New("should not dial")
	}))
	require.NoError(t, err)

	_, err = client.Snapshot(t.Context(), &SnapshotRequest{Kind: SnapshotKindUnspecified})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported snapshot kind")
	require.False(t, dialed)
}

func TestGRPCSnapshotClientRejectsNilDialResult(t *testing.T) {
	t.Parallel()

	client, err := NewGRPCSnapshotClient(uuid.MustParse("00000000-0000-0000-0000-00000000a003"), NodeDialerFunc(func(context.Context, uuid.UUID) (*agentclient.Client, error) {
		return nil, nil
	}))
	require.NoError(t, err)

	_, err = client.Snapshot(t.Context(), &SnapshotRequest{Kind: SnapshotKindRecipient})
	require.Error(t, err)
	require.Contains(t, err.Error(), "nil agent client")
}

func TestGRPCSnapshotStreamWrapsFailedPreconditionAndClosesConnection(t *testing.T) {
	t.Parallel()

	dav := &testDAVSnapshotServer{err: status.Error(codes.FailedPrecondition, "mailbox ownership mismatch")}
	agent, conn := startGRPCSnapshotAgent(t, dav)
	client, err := NewGRPCSnapshotClient(uuid.MustParse("00000000-0000-0000-0000-00000000a004"), NodeDialerFunc(func(context.Context, uuid.UUID) (*agentclient.Client, error) {
		return agent, nil
	}))
	require.NoError(t, err)

	stream, err := client.Snapshot(t.Context(), &SnapshotRequest{Kind: SnapshotKindAddressbook})
	require.NoError(t, err)

	_, err = stream.Recv()
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent snapshot failed precondition")
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Eventually(t, func() bool {
		return conn.GetState() == connectivity.Shutdown
	}, time.Second, 10*time.Millisecond)
}
