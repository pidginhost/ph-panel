package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// uploadStream records the chunks an upload sent.
type uploadStream struct {
	grpc.ClientStream
	sent     []*agentv1.UploadArchiveRequest
	sendErr  error
	closeErr error
	resp     *agentv1.UploadArchiveResponse
	closed   bool
}

func (u *uploadStream) Send(req *agentv1.UploadArchiveRequest) error {
	if u.sendErr != nil {
		return u.sendErr
	}
	// Copy: the caller reuses its chunk buffer between sends, so retaining the
	// request would let a later chunk rewrite what an earlier one recorded.
	clone := &agentv1.UploadArchiveRequest{
		StagingId: req.GetStagingId(), Offset: req.GetOffset(),
		Data:     append([]byte(nil), req.GetData()...),
		TenantId: req.GetTenantId(), MaxBytes: req.GetMaxBytes(),
	}
	u.sent = append(u.sent, clone)
	return nil
}

func (u *uploadStream) CloseAndRecv() (*agentv1.UploadArchiveResponse, error) {
	u.closed = true
	if u.closeErr != nil {
		return nil, u.closeErr
	}
	if u.resp != nil {
		return u.resp, nil
	}
	var size uint64
	id := "slot-1"
	for _, req := range u.sent {
		if end := req.Offset + uint64(len(req.Data)); end > size {
			size = end
		}
		if req.StagingId != "" {
			id = req.StagingId
		}
	}
	return &agentv1.UploadArchiveResponse{StagingId: id, BytesWritten: size}, nil
}

func TestUploadArchiveChunksTheWholeArchive(t *testing.T) {
	body := bytes.Repeat([]byte("A"), 5000)
	stream := &uploadStream{}

	staged, err := uploadArchive(t.Context(), stream, bytes.NewReader(body), uploadOptions{
		TenantID: "tenant-1", TotalBytes: int64(len(body)), ChunkBytes: 2048,
	})
	require.NoError(t, err)
	require.Equal(t, "slot-1", staged)

	var rebuilt []byte
	for i, req := range stream.sent {
		require.Equal(t, uint64(len(rebuilt)), req.GetOffset(),
			"chunk %d must declare the offset it starts at, or a resume cannot line up", i)
		rebuilt = append(rebuilt, req.GetData()...)
	}
	require.Equal(t, body, rebuilt, "every byte of the archive must reach the node")
}

func TestUploadArchivePartialAcknowledgementCannotExceedTotal(t *testing.T) {
	stream := &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "slot-1", BytesWritten: 11}}
	_, err := uploadArchive(t.Context(), stream, strings.NewReader("data"), uploadOptions{
		TenantID: "tenant-1", TotalBytes: 10, PartialEnd: 4,
	})
	require.Error(t, err)
}

func TestUploadArchiveRejectsPartialEndOutsideArchive(t *testing.T) {
	for _, end := range []int64{-1, 4, 11} {
		stream := &uploadStream{}
		_, err := uploadArchive(t.Context(), stream, strings.NewReader("data"), uploadOptions{
			TenantID: "tenant-1", StagingID: "slot-1", TotalBytes: 10, ResumeOffset: 4, PartialEnd: end,
		})
		require.Error(t, err)
		require.Empty(t, stream.sent)
	}
}

// TestUploadArchiveSendsTheTenantOnEveryChunk: the node checks the request's
// tenant against the slot's on both branches, so a chunk that omits it would
// be refused mid-stream after the earlier ones already landed.
func TestUploadArchiveSendsTheTenantOnEveryChunk(t *testing.T) {
	stream := &uploadStream{}
	_, err := uploadArchive(t.Context(), stream, bytes.NewReader(bytes.Repeat([]byte("B"), 3000)), uploadOptions{
		TenantID: "tenant-1", TotalBytes: 3000, ChunkBytes: 1024,
	})
	require.NoError(t, err)
	require.NotEmpty(t, stream.sent)
	for _, req := range stream.sent {
		require.Equal(t, "tenant-1", req.GetTenantId())
	}
}

// TestUploadArchiveDeclaresTheTotalSizeNotTheRemainder is the documented
// landmine: max_bytes is the finished archive's total size. Sending the bytes
// still to go would have a resume refused the moment its offset passed the
// number it declared.
func TestUploadArchiveDeclaresTheTotalSizeNotTheRemainder(t *testing.T) {
	stream := &uploadStream{}
	_, err := uploadArchive(t.Context(), stream, bytes.NewReader(bytes.Repeat([]byte("C"), 1024)), uploadOptions{
		StagingID: "slot-1", TenantID: "tenant-1", TotalBytes: 4096, ChunkBytes: 1024, ResumeOffset: 3072,
	})
	require.NoError(t, err)
	require.NotEmpty(t, stream.sent)
	for _, req := range stream.sent {
		require.Equal(t, uint64(4096), req.GetMaxBytes(),
			"max_bytes is the archive's total size, never the remaining bytes")
	}
	require.Equal(t, uint64(3072), stream.sent[0].GetOffset(), "a resume continues where it stopped")
}

func TestUploadArchiveNamesAnExistingSlotOnResume(t *testing.T) {
	stream := &uploadStream{}
	_, err := uploadArchive(t.Context(), stream, bytes.NewReader([]byte("data")), uploadOptions{
		StagingID: "slot-9", TenantID: "tenant-1", TotalBytes: 4, ChunkBytes: 4, ResumeOffset: 0,
	})
	require.NoError(t, err)
	require.Equal(t, "slot-9", stream.sent[0].GetStagingId())
}

// TestUploadArchiveOpensASlotWhenNoneIsNamed: an upload-source job never calls
// StageArchive, so this stream is the only place its slot can come from.
func TestUploadArchiveOpensASlotWhenNoneIsNamed(t *testing.T) {
	stream := &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "fresh-slot", BytesWritten: 4}}
	staged, err := uploadArchive(t.Context(), stream, bytes.NewReader([]byte("data")), uploadOptions{
		TenantID: "tenant-1", TotalBytes: 4, ChunkBytes: 4,
	})
	require.NoError(t, err)
	require.Empty(t, stream.sent[0].GetStagingId(), "an empty id is what asks the node to open one")
	require.Equal(t, "fresh-slot", staged)
}

func TestUploadArchiveRequiresATenant(t *testing.T) {
	_, err := uploadArchive(t.Context(), &uploadStream{}, bytes.NewReader([]byte("x")), uploadOptions{TotalBytes: 1})
	require.Error(t, err)
}

func TestUploadArchivePropagatesASendFailure(t *testing.T) {
	stream := &uploadStream{sendErr: errors.New("node hung up")}
	_, err := uploadArchive(context.Background(), stream, bytes.NewReader([]byte("x")), uploadOptions{
		TenantID: "tenant-1", TotalBytes: 1,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "node hung up")
}

// applyClient is a fake MigrationServiceClient covering the two calls the
// node-side transfer makes.
type applyClient struct {
	agentv1.MigrationServiceClient
	upload      *uploadStream
	applyReq    *agentv1.ApplyDataRequest
	applyMsgs   []*agentv1.ApplyProgress
	applyErr    error
	uploadCtx   context.Context
	progressErr error
}

func (a *applyClient) UploadArchive(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse], error) {
	a.uploadCtx = ctx
	return a.upload, nil
}

func (a *applyClient) ApplyData(_ context.Context, req *agentv1.ApplyDataRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentv1.ApplyProgress], error) {
	a.applyReq = req
	if a.applyErr != nil {
		return nil, a.applyErr
	}
	return &applyStream{msgs: a.applyMsgs, err: a.progressErr}, nil
}

// TestTransferArchiveUploadsThenApplies pins the replacement for the deleted
// panel-in-path transfer: the archive goes to the node once and the node does
// the work, instead of the panel reading every docroot, dump and Maildir out
// of the archive and streaming them through itself.
func TestTransferArchiveUploadsThenApplies(t *testing.T) {
	client := &applyClient{
		upload: &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "slot-7", BytesWritten: 2048}},
		applyMsgs: []*agentv1.ApplyProgress{
			{Kind: "docroot", Name: "public_html", Status: "ok"},
		},
	}

	outcome, err := TransferArchive(t.Context(), client, TransferRequest{
		TenantID: "tenant-1",
		Archive:  bytes.NewReader(bytes.Repeat([]byte("Z"), 2048)),
		Size:     2048,
		Plan:     applyPlan(),
		Credentials: map[string]DatabaseCredential{
			"bob_wp": {Username: "bob_wp", Password: "generated"},
		},
	})
	require.NoError(t, err)
	require.Len(t, outcome.Actions, 1)
	require.False(t, outcome.HasProblems)

	require.NotNil(t, client.applyReq)
	require.Equal(t, "slot-7", client.applyReq.GetStagingId(),
		"apply must target the slot the upload actually opened")
	require.Equal(t, "tenant-1", client.applyReq.GetTenantId())
	require.NotEmpty(t, client.applyReq.GetDocroots())
}

func TestTransferArchiveRequiresAPlan(t *testing.T) {
	client := &applyClient{upload: &uploadStream{}}
	_, err := TransferArchive(t.Context(), client, TransferRequest{
		TenantID: "tenant-1", Archive: bytes.NewReader([]byte("x")), Size: 1,
	})
	require.Error(t, err)
}

func TestUploadArchiveRejectsInvalidBounds(t *testing.T) {
	for _, tc := range []struct {
		name          string
		total, offset int64
		slot          string
		chunk         int
	}{
		{name: "negative size", total: -1},
		{name: "zero size"},
		{name: "negative offset", total: 4, offset: -1, slot: "slot"},
		{name: "offset past end", total: 4, offset: 5, slot: "slot"},
		{name: "resume without slot", total: 4, offset: 2},
		{name: "oversized chunk", total: 4, chunk: 4 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := &uploadStream{}
			_, err := uploadArchive(t.Context(), stream, strings.NewReader("data"), uploadOptions{TenantID: "tenant", TotalBytes: tc.total, ResumeOffset: tc.offset, StagingID: tc.slot, ChunkBytes: tc.chunk})
			require.Error(t, err)
			require.Empty(t, stream.sent)
		})
	}
}

func TestUploadArchiveRejectsLengthMismatch(t *testing.T) {
	for _, body := range []string{"dat", "data!"} {
		t.Run(body, func(t *testing.T) {
			stream := &uploadStream{}
			_, err := uploadArchive(t.Context(), stream, strings.NewReader(body), uploadOptions{TenantID: "tenant", TotalBytes: 4, ChunkBytes: 2})
			require.Error(t, err)
			require.False(t, stream.closed, "an incomplete archive must not be committed")
			for _, req := range stream.sent {
				require.LessOrEqual(t, req.Offset+uint64(len(req.Data)), uint64(4))
			}
		})
	}
}

func TestUploadArchiveChecksAcknowledgement(t *testing.T) {
	for _, resp := range []*agentv1.UploadArchiveResponse{
		{StagingId: "slot", BytesWritten: 3},
		{StagingId: "slot", BytesWritten: 5},
		{StagingId: "different-slot", BytesWritten: 4},
		{BytesWritten: 4},
	} {
		stream := &uploadStream{resp: resp}
		_, err := uploadArchive(t.Context(), stream, strings.NewReader("data"), uploadOptions{TenantID: "tenant", StagingID: "slot", TotalBytes: 4})
		require.Error(t, err)
	}
}

func TestUploadArchiveCompletedResumeSendsSlot(t *testing.T) {
	stream := &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "slot", BytesWritten: 4}}
	id, err := uploadArchive(t.Context(), stream, strings.NewReader(""), uploadOptions{TenantID: "tenant", StagingID: "slot", TotalBytes: 4, ResumeOffset: 4})
	require.NoError(t, err)
	require.Equal(t, "slot", id)
	require.Len(t, stream.sent, 1, "the node refuses a stream with no identifying request")
	require.Equal(t, uint64(4), stream.sent[0].Offset)
	require.Empty(t, stream.sent[0].Data)
}

func TestTransferArchiveRejectsPlanBeforeUploading(t *testing.T) {
	client := &applyClient{upload: &uploadStream{}}
	_, err := TransferArchive(t.Context(), client, TransferRequest{TenantID: "tenant", Archive: strings.NewReader("data"), Size: 4, Plan: applyPlan()})
	require.ErrorContains(t, err, "credential")
	require.Nil(t, client.uploadCtx, "invalid work must not strand a staged archive")
}

type failingArchiveReader struct{}

func (failingArchiveReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestTransferArchiveCancelsUploadOnReadFailure(t *testing.T) {
	client := &applyClient{upload: &uploadStream{}}
	_, err := TransferArchive(t.Context(), client, TransferRequest{TenantID: "tenant", Archive: failingArchiveReader{}, Size: 4, Plan: &MigrationPlan{}})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NotNil(t, client.uploadCtx)
	require.ErrorIs(t, client.uploadCtx.Err(), context.Canceled, "the server must be released from Recv after the local reader fails")
	require.Nil(t, client.applyReq)
}

func TestTransferArchiveReportsResourceFailures(t *testing.T) {
	for _, msg := range []*agentv1.ApplyProgress{
		{Kind: "database", Name: "db", Status: "error", Detail: "dump failed"},
		{Kind: "docroot", Name: "public_html", Status: "skip"},
	} {
		client := &applyClient{upload: &uploadStream{}, applyMsgs: []*agentv1.ApplyProgress{msg}}
		outcome, err := TransferArchive(t.Context(), client, TransferRequest{TenantID: "tenant", Archive: strings.NewReader("data"), Size: 4, Plan: &MigrationPlan{}})
		require.Error(t, err, "CLI automation must observe a failed transfer")
		require.NotNil(t, outcome)
		require.True(t, outcome.HasProblems)
		require.Len(t, outcome.Actions, 1)
	}
}

func TestTransferArchivePreservesPartialProgress(t *testing.T) {
	client := &applyClient{upload: &uploadStream{}, applyMsgs: []*agentv1.ApplyProgress{{Kind: "docroot", Name: "public_html", Status: "ok"}}, progressErr: io.ErrUnexpectedEOF}
	outcome, err := TransferArchive(t.Context(), client, TransferRequest{TenantID: "tenant", Archive: strings.NewReader("data"), Size: 4, Plan: &MigrationPlan{}})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NotNil(t, outcome)
	require.Len(t, outcome.Actions, 1, "completed resources must survive a later stream failure")
}

func TestTransferArchiveCarriesDumpsLargerThanUnaryRPCLimit(t *testing.T) {
	dump := strings.Repeat("INSERT INTO data VALUES (1);\n", 200000)
	require.Greater(t, len(dump), 4<<20)
	var archive bytes.Buffer
	gz, err := gzip.NewWriterLevel(&archive, gzip.NoCompression)
	require.NoError(t, err)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "cpmove-bob/mysql/bob_wp.sql", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(dump))}))
	_, err = io.WriteString(tw, dump)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	plan, err := Parse(bytes.NewReader(archive.Bytes()))
	require.NoError(t, err)
	client := &applyClient{upload: &uploadStream{}, applyMsgs: []*agentv1.ApplyProgress{{Kind: "database", Name: "bob_wp", Status: "ok"}}}
	outcome, err := TransferArchive(t.Context(), client, TransferRequest{TenantID: "tenant", Archive: bytes.NewReader(archive.Bytes()), Size: int64(archive.Len()), Plan: plan, Credentials: map[string]DatabaseCredential{"bob_wp": {Username: "bob_wp", Password: "generated"}}})
	require.NoError(t, err)
	require.Len(t, outcome.Actions, 1)
	var received bytes.Buffer
	for _, req := range client.upload.sent {
		require.LessOrEqual(t, len(req.Data), UploadChunkBytes)
		require.Equal(t, uint64(received.Len()), req.Offset)
		received.Write(req.Data)
	}
	require.Equal(t, archive.Bytes(), received.Bytes())
	require.Len(t, client.applyReq.Databases, 1)
	require.Equal(t, "mysql/bob_wp.sql", client.applyReq.Databases[0].ArchivePath)
}

type stalledArchiveReader struct{}

func (stalledArchiveReader) Read([]byte) (int, error) { return 0, nil }

func TestUploadArchiveStopsWhenReaderMakesNoProgress(t *testing.T) {
	_, err := uploadArchive(t.Context(), &uploadStream{}, stalledArchiveReader{}, uploadOptions{TenantID: "tenant", TotalBytes: 4})
	require.ErrorIs(t, err, io.ErrNoProgress)
}

func TestUploadArchiveReceivesServerRefusalAfterSendEOF(t *testing.T) {
	refusal := errors.New("staging space exhausted")
	stream := &uploadStream{sendErr: io.EOF, closeErr: refusal}
	_, err := uploadArchive(t.Context(), stream, strings.NewReader("data"), uploadOptions{TenantID: "tenant", TotalBytes: 4})
	require.ErrorIs(t, err, refusal)
}
