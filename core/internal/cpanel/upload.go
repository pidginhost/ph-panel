package cpanel

import (
	"context"
	"errors"
	"fmt"
	"io"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// uploadSender is the sending half of the agent's migration UploadArchive
// stream.
type uploadSender interface {
	Send(*agentv1.UploadArchiveRequest) error
	CloseAndRecv() (*agentv1.UploadArchiveResponse, error)
}

// ArchiveChunk is one message of an archive upload stream.
type ArchiveChunk struct {
	StagingID string
	TenantID  string
	Offset    uint64
	Data      []byte
	MaxBytes  uint64
}

// ArchiveStream is the sending half of a node's archive upload stream. The
// migration service and the site service each have one with their own
// message types and the same staging rules on the node, so one sender
// serves both through this.
type ArchiveStream interface {
	Send(ArchiveChunk) error
	// CloseAndRecv ends the stream and returns the slot the node wrote to
	// and that slot's whole size.
	CloseAndRecv() (stagingID string, bytesWritten uint64, err error)
}

// migrationStream adapts the migration service's stream.
type migrationStream struct{ stream uploadSender }

func (m migrationStream) Send(c ArchiveChunk) error {
	return m.stream.Send(&agentv1.UploadArchiveRequest{
		StagingId: c.StagingID, Offset: c.Offset, Data: c.Data, TenantId: c.TenantID, MaxBytes: c.MaxBytes,
	})
}

func (m migrationStream) CloseAndRecv() (string, uint64, error) {
	resp, err := m.stream.CloseAndRecv()
	if err != nil {
		return "", 0, err
	}
	return resp.GetStagingId(), resp.GetBytesWritten(), nil
}

// UploadChunkBytes is how much of the archive each request carries. Large
// enough that a multi-gigabyte account does not cost a million round trips,
// small enough to stay well inside the agent's receive limit.
const UploadChunkBytes = 1 << 20

type uploadOptions struct {
	// StagingID names an existing slot. Empty asks the node to open one, which
	// is how an upload-source job gets its slot: it never calls StageArchive,
	// so this stream is the only place a slot can come from.
	StagingID string
	TenantID  string
	// TotalBytes is the finished archive's size. It becomes max_bytes on every
	// chunk, and it is the total rather than the remainder even on a resume:
	// the node credits back what the slot already holds, so declaring the
	// remaining count would have the resume refused as soon as its offset
	// passed that number.
	TotalBytes int64
	// ResumeOffset continues an interrupted upload. A repeated offset is
	// idempotent on the node. The reader must already be at this offset.
	ResumeOffset int64
	ChunkBytes   int
	// PartialEnd marks a stream that carries one slice of the archive rather
	// than the rest of it, and names the archive offset that slice ends at.
	// Zero means the stream runs to the end of the archive.
	//
	// The browser upload needs this: each HTTP request forwards a slice and
	// closes its stream, so the completeness checks have to apply to the
	// slice. Without it every request but the last is reported as a short
	// archive.
	PartialEnd int64
}

// finalOffset is where this stream is expected to leave the archive.
func (opts uploadOptions) finalOffset() uint64 {
	if opts.PartialEnd > 0 {
		return uint64(opts.PartialEnd) // #nosec G115 -- validate bounds it to [ResumeOffset, TotalBytes]
	}
	return uint64(opts.TotalBytes) // #nosec G115 -- validate rejects nonpositive sizes
}

// validate reports options no upload can satisfy. Its errors carry no
// prefix; the caller names the upload.
func (opts uploadOptions) validate() error {
	if opts.TenantID == "" {
		return errors.New("an archive upload needs a destination tenant")
	}
	if opts.TotalBytes <= 0 {
		return errors.New("the archive size must be positive")
	}
	if opts.ResumeOffset < 0 || opts.ResumeOffset > opts.TotalBytes {
		return errors.New("the resume offset is outside the archive")
	}
	if opts.ResumeOffset > 0 && opts.StagingID == "" {
		return errors.New("a resume needs an existing staging slot")
	}
	if opts.ChunkBytes > UploadChunkBytes {
		return errors.New("the archive chunk exceeds the upload limit")
	}
	if opts.PartialEnd != 0 {
		if opts.PartialEnd <= opts.ResumeOffset || opts.PartialEnd > opts.TotalBytes {
			return errors.New("the archive slice is outside the archive")
		}
	}
	return nil
}

// uploadArchive streams a local archive into a node's migration staging
// slot.
func uploadArchive(ctx context.Context, stream uploadSender, archive io.Reader, opts uploadOptions) (string, error) {
	slot, err := streamArchive(ctx, migrationStream{stream}, archive, opts)
	if err != nil {
		return "", fmt.Errorf("cpanel migration: %w", err)
	}
	return slot, nil
}

// UploadArchiveSlice streams span of an archive, read from body, into the
// node's staging slot stagingID, or into a new slot when stagingID is
// empty, and returns the slot. The node must already hold the archive up
// to span.Start.
func UploadArchiveSlice(ctx context.Context, stream ArchiveStream, body io.Reader, tenantID, stagingID string, span ArchiveRange) (string, error) {
	return streamArchive(ctx, stream, body, uploadOptions{
		StagingID:    stagingID,
		TenantID:     tenantID,
		TotalBytes:   span.Total,
		ResumeOffset: span.Start,
		PartialEnd:   span.End,
	})
}

// streamArchive streams an archive into a node's staging slot. Its errors
// carry no prefix; the caller names the upload.
func streamArchive(ctx context.Context, stream ArchiveStream, archive io.Reader, opts uploadOptions) (string, error) {
	if err := opts.validate(); err != nil {
		return "", err
	}
	chunkBytes := opts.ChunkBytes
	if chunkBytes <= 0 {
		chunkBytes = UploadChunkBytes
	}
	maxBytes := uint64(opts.TotalBytes) // #nosec G115 -- validate rejects nonpositive sizes
	offset := uint64(opts.ResumeOffset) // #nosec G115 -- validate bounds the offset to [0, TotalBytes]
	final := opts.finalOffset()
	buf := make([]byte, chunkBytes)
	sent := false
	emptyReads := 0

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := archive.Read(buf)
		if uint64(n) > final-offset { // #nosec G115 -- io.Reader returns a nonnegative count
			return "", errors.New("archive exceeds its declared size")
		}
		if n > 0 || (!sent && errors.Is(readErr, io.EOF) && offset == final) {
			chunk := ArchiveChunk{
				StagingID: opts.StagingID,
				Offset:    offset,
				Data:      buf[:n],
				TenantID:  opts.TenantID,
				MaxBytes:  maxBytes,
			}
			if err := stream.Send(chunk); err != nil {
				if errors.Is(err, io.EOF) {
					// Send reports EOF when the server has already refused the
					// upload; receiving exposes the actionable gRPC status.
					if _, _, recvErr := stream.CloseAndRecv(); recvErr != nil {
						return "", fmt.Errorf("node refused the archive: %w", recvErr)
					}
				}
				return "", fmt.Errorf("send an archive chunk: %w", err)
			}
			offset += uint64(n) // #nosec G115 -- n is a non-negative read count
			sent = true
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("read the archive: %w", readErr)
		}
		if n == 0 {
			emptyReads++
			if emptyReads >= 100 {
				return "", fmt.Errorf("read the archive: %w", io.ErrNoProgress)
			}
		} else {
			emptyReads = 0
		}
	}
	if offset != final {
		return "", fmt.Errorf("archive is shorter than its declared size: %w", io.ErrUnexpectedEOF)
	}

	staged, written, err := stream.CloseAndRecv()
	if err != nil {
		return "", fmt.Errorf("finish the archive upload: %w", err)
	}
	// The node returns the slot it wrote to, which is the only way a caller
	// that did not name one learns its id.
	if staged == "" {
		return "", errors.New("the node accepted the archive but named no staging slot")
	}
	if opts.StagingID != "" && staged != opts.StagingID {
		return "", errors.New("the node acknowledged a different staging slot")
	}
	// bytes_written is the slot's whole size after the write, not this
	// stream's contribution, so a re-sent slice legitimately reports more than
	// it carried, but it still cannot exceed the declared archive total.
	if written < final {
		return "", errors.New("the node acknowledged an incomplete archive")
	}
	if written > maxBytes {
		return "", errors.New("the node acknowledged an oversized archive")
	}
	return staged, nil
}

// TransferRequest is one account's bulk data move to its destination node.
type TransferRequest struct {
	TenantID string
	Archive  io.Reader
	// Size is the archive's total length, which the node uses as its transfer
	// ceiling.
	Size        int64
	Plan        *MigrationPlan
	Credentials map[string]DatabaseCredential
	// StaticSites lists the domains whose files are left alone.
	StaticSites StaticSiteReader
	ChunkBytes  int
}

// TransferArchive uploads a cpmove archive to the destination node and has the
// node apply it.
//
// This replaces the panel-side data path, which read every document root,
// database dump and Maildir out of the archive and streamed each through the
// panel. That put the panel in the path of every byte and capped a database
// dump at just under 4 MiB, because the dump had to fit a unary RPC. Here the
// archive crosses once and the node does the work against a local file, so the
// dump size limit disappears with it.
func TransferArchive(ctx context.Context, client agentv1.MigrationServiceClient, req TransferRequest) (*TransferOutcome, error) {
	if req.Plan == nil {
		return nil, errors.New("cpanel migration: a transfer needs the parsed plan")
	}
	if req.Archive == nil {
		return nil, errors.New("cpanel migration: a transfer needs the archive")
	}
	opts := uploadOptions{TenantID: req.TenantID, TotalBytes: req.Size, ChunkBytes: req.ChunkBytes}
	if err := opts.validate(); err != nil {
		return nil, fmt.Errorf("cpanel migration: %w", err)
	}
	// Validate before staging gigabytes. The slot id is assigned after upload.
	applyReq, err := buildApplyWork(req.TenantID, req.Plan, req.Credentials)
	if err != nil {
		return nil, err
	}
	// A local read failure otherwise leaves the server waiting for another
	// chunk, retaining its stream and staging lease until the caller exits.
	uploadCtx, cancelUpload := context.WithTimeout(ctx, nodeWorkTimeout)
	defer cancelUpload()

	stream, err := client.UploadArchive(uploadCtx)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: open the archive upload: %w", nodeWorkError(ctx, uploadCtx, err))
	}
	stagingID, err := uploadArchive(uploadCtx, stream, req.Archive, opts)
	if err != nil {
		return nil, nodeWorkError(ctx, uploadCtx, err)
	}
	cancelUpload()

	applyReq.StagingId = stagingID
	refused, err := leaveOutStaticSites(ctx, req.StaticSites, applyReq, req.Plan)
	if err != nil {
		return nil, err
	}
	applyCtx, cancelApply := context.WithTimeout(ctx, nodeWorkTimeout)
	defer cancelApply()
	progress, err := client.ApplyData(applyCtx, applyReq)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: start the node-side apply: %w", nodeWorkError(ctx, applyCtx, err))
	}
	outcome, err := collectApplyProgress(progress)
	outcome.prepend(refused)
	if err != nil {
		return outcome, nodeWorkError(ctx, applyCtx, err)
	}
	if outcome.HasProblems {
		return outcome, fmt.Errorf("cpanel migration: data transfer completed with %d problem(s)", len(outcome.Problems))
	}
	return outcome, nil
}
