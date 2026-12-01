package index

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// NodeDialer returns a connected pkg/agentclient.Client for the
// requested node. The snapshotter calls this per pending-resync row;
// the returned client is closed when the snapshot stream terminates.
// The dialer's implementation is responsible for endpoint lookup
// (nodes.agent_url) and any connection reuse.
type NodeDialer interface {
	Dial(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error)
}

// NodeDialerFunc adapts a function to NodeDialer.
type NodeDialerFunc func(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error)

// Dial implements NodeDialer.
func (f NodeDialerFunc) Dial(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error) {
	if f == nil {
		return nil, errors.New("index: nil node dialer")
	}
	return f(ctx, nodeID)
}

// GRPCSnapshotClient is the production SnapshotClient. Each
// `Snapshot` call dials the supplied agent via the NodeDialer, opens
// the `AgentDAVService.Snapshot` server-stream, and adapts each
// proto record into the local `SnapshotRecord` type.
type GRPCSnapshotClient struct {
	nodeID uuid.UUID
	dialer NodeDialer
}

// NewGRPCSnapshotClient builds a SnapshotClient scoped to one
// (node_id) target. The snapshotter constructs one of these per
// pending-resync row.
func NewGRPCSnapshotClient(nodeID uuid.UUID, dialer NodeDialer) (*GRPCSnapshotClient, error) {
	if dialer == nil {
		return nil, errors.New("index: snapshot dialer is required")
	}
	if nodeID == uuid.Nil {
		return nil, errors.New("index: snapshot node id is required")
	}
	return &GRPCSnapshotClient{nodeID: nodeID, dialer: dialer}, nil
}

// Snapshot opens the server-stream and returns a SnapshotStream the
// caller drains until io.EOF.
func (c *GRPCSnapshotClient) Snapshot(ctx context.Context, req *SnapshotRequest) (SnapshotStream, error) {
	if c == nil {
		return nil, errors.New("index: nil grpc snapshot client")
	}
	if c.dialer == nil {
		return nil, errors.New("index: snapshot dialer is required")
	}
	if req == nil {
		return nil, errors.New("index: nil snapshot request")
	}
	pbKind, ok := toProtoSnapshotKind(req.Kind)
	if !ok {
		return nil, fmt.Errorf("index: unsupported snapshot kind %d", req.Kind)
	}

	client, err := c.dialer.Dial(ctx, c.nodeID)
	if err != nil {
		return nil, fmt.Errorf("index: dial agent %s: %w", c.nodeID, err)
	}
	if client == nil || client.Conn() == nil {
		if client != nil {
			_ = client.Close()
		}
		return nil, errors.New("index: snapshot dialer returned nil agent client")
	}

	pbReq := &agentv1.SnapshotRequest{
		TenantId:       req.TenantID,
		MailboxAddress: req.MailboxAddress,
		Kind:           pbKind,
		SinceSeq:       req.SinceSeq,
	}

	stream, err := agentv1.NewAgentDAVServiceClient(client.Conn()).Snapshot(ctx, pbReq)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("index: open snapshot stream: %w", grpcSnapshotError(err))
	}
	return &grpcSnapshotStream{stream: stream, closeClient: client.Close}, nil
}

type grpcSnapshotStream struct {
	stream      agentv1.AgentDAVService_SnapshotClient
	closeOnce   sync.Once
	closeClient func() error
}

func (s *grpcSnapshotStream) Recv() (*SnapshotRecord, error) {
	if s == nil {
		return nil, io.EOF
	}
	if s.stream == nil {
		s.close()
		return nil, io.EOF
	}
	rec, err := s.stream.Recv()
	if err != nil {
		s.close()
		s.stream = nil
		return nil, grpcSnapshotError(err)
	}
	local, ok := fromProtoSnapshotKind(rec.GetKind())
	if !ok {
		// Forward as an empty kind so the puller drops the record.
		// Returning an error would abort the whole stream on a
		// single malformed record, which is too aggressive.
		return &SnapshotRecord{
			Kind:       SnapshotKindUnspecified,
			Seq:        rec.GetSeq(),
			OccurredAt: rec.GetOccurredAt().AsTime(),
			Metadata:   rec.GetMetadata(),
		}, nil
	}
	return &SnapshotRecord{
		Kind:       local,
		Seq:        rec.GetSeq(),
		OccurredAt: rec.GetOccurredAt().AsTime(),
		Metadata:   rec.GetMetadata(),
	}, nil
}

func (s *grpcSnapshotStream) close() {
	if s.closeClient == nil {
		return
	}
	s.closeOnce.Do(func() {
		_ = s.closeClient()
	})
}

func grpcSnapshotError(err error) error {
	if status.Code(err) == codes.FailedPrecondition {
		return fmt.Errorf("index: agent snapshot failed precondition: %w", err)
	}
	return err
}

func toProtoSnapshotKind(k SnapshotKind) (agentv1.SnapshotKind, bool) {
	switch k {
	case SnapshotKindAddressbook:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_ADDRESSBOOK, true
	case SnapshotKindContact:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_CONTACT, true
	case SnapshotKindRecipient:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_RECIPIENT, true
	case SnapshotKindCalendar:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_CALENDAR, true
	case SnapshotKindEvent:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_EVENT, true
	case SnapshotKindDraft:
		return agentv1.SnapshotKind_SNAPSHOT_KIND_DRAFT, true
	}
	return agentv1.SnapshotKind_SNAPSHOT_KIND_UNSPECIFIED, false
}

func fromProtoSnapshotKind(k agentv1.SnapshotKind) (SnapshotKind, bool) {
	switch k {
	case agentv1.SnapshotKind_SNAPSHOT_KIND_ADDRESSBOOK:
		return SnapshotKindAddressbook, true
	case agentv1.SnapshotKind_SNAPSHOT_KIND_CONTACT:
		return SnapshotKindContact, true
	case agentv1.SnapshotKind_SNAPSHOT_KIND_RECIPIENT:
		return SnapshotKindRecipient, true
	case agentv1.SnapshotKind_SNAPSHOT_KIND_CALENDAR:
		return SnapshotKindCalendar, true
	case agentv1.SnapshotKind_SNAPSHOT_KIND_EVENT:
		return SnapshotKindEvent, true
	case agentv1.SnapshotKind_SNAPSHOT_KIND_DRAFT:
		return SnapshotKindDraft, true
	}
	return SnapshotKindUnspecified, false
}
