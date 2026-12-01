package cpanel

import (
	"context"
	"errors"
	"fmt"
	"io"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// uploadSender is the sending half of the agent's UploadArchive stream.
type uploadSender interface {
	Send(*agentv1.UploadArchiveRequest) error
	CloseAndRecv() (*agentv1.UploadArchiveResponse, error)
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

func (opts uploadOptions) validate() error {
	if opts.TenantID == "" {
		return errors.New("cpanel migration: an archive upload needs a destination tenant")
	}
	if opts.TotalBytes <= 0 {
		return errors.New("cpanel migration: the archive size must be positive")
	}
	if opts.ResumeOffset < 0 || opts.ResumeOffset > opts.TotalBytes {
		return errors.New("cpanel migration: the resume offset is outside the archive")
	}
	if opts.ResumeOffset > 0 && opts.StagingID == "" {
		return errors.New("cpanel migration: a resume needs an existing staging slot")
	}
	if opts.ChunkBytes > UploadChunkBytes {
		return errors.New("cpanel migration: the archive chunk exceeds the upload limit")
	}
	if opts.PartialEnd != 0 {
		if opts.PartialEnd <= opts.ResumeOffset || opts.PartialEnd > opts.TotalBytes {
			return errors.New("cpanel migration: the archive slice is outside the archive")
		}
	}
	return nil
}

// uploadArchive streams a local archive into a node's staging slot.
func uploadArchive(ctx context.Context, stream uploadSender, archive io.Reader, opts uploadOptions) (string, error) {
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
			return "", errors.New("cpanel migration: archive exceeds its declared size")
		}
		if n > 0 || (!sent && errors.Is(readErr, io.EOF) && offset == final) {
			req := &agentv1.UploadArchiveRequest{
				StagingId: opts.StagingID,
				Offset:    offset,
				Data:      buf[:n],
				TenantId:  opts.TenantID,
				MaxBytes:  maxBytes,
			}
			if err := stream.Send(req); err != nil {
				if errors.Is(err, io.EOF) {
					// Send reports EOF when the server has already refused the
					// upload; receiving exposes the actionable gRPC status.
					if _, recvErr := stream.CloseAndRecv(); recvErr != nil {
						return "", fmt.Errorf("cpanel migration: node refused the archive: %w", recvErr)
					}
				}
				return "", fmt.Errorf("cpanel migration: send an archive chunk: %w", err)
			}
			offset += uint64(n) // #nosec G115 -- n is a non-negative read count
			sent = true
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("cpanel migration: read the archive: %w", readErr)
		}
		if n == 0 {
			emptyReads++
			if emptyReads >= 100 {
				return "", fmt.Errorf("cpanel migration: read the archive: %w", io.ErrNoProgress)
			}
		} else {
			emptyReads = 0
		}
	}
	if offset != final {
		return "", fmt.Errorf("cpanel migration: archive is shorter than its declared size: %w", io.ErrUnexpectedEOF)
	}

	resp, err := stream.CloseAndRecv()
	if err != nil {
		return "", fmt.Errorf("cpanel migration: finish the archive upload: %w", err)
	}
	// The node returns the slot it wrote to, which is the only way a caller
	// that did not name one learns its id.
	staged := resp.GetStagingId()
	if staged == "" {
		return "", errors.New("cpanel migration: the node accepted the archive but named no staging slot")
	}
	if opts.StagingID != "" && staged != opts.StagingID {
		return "", errors.New("cpanel migration: the node acknowledged a different staging slot")
	}
	// bytes_written is the slot's whole size after the write, not this
	// stream's contribution, so a re-sent slice legitimately reports more than
	// it carried, but it still cannot exceed the declared archive total.
	if resp.GetBytesWritten() < final {
		return "", errors.New("cpanel migration: the node acknowledged an incomplete archive")
	}
	if resp.GetBytesWritten() > maxBytes {
		return "", errors.New("cpanel migration: the node acknowledged an oversized archive")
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
		return nil, err
	}
	// Validate before staging gigabytes. The slot id is assigned after upload.
	applyReq, err := buildApplyWork(req.TenantID, req.Plan, req.Credentials)
	if err != nil {
		return nil, err
	}
	// A local read failure otherwise leaves the server waiting for another
	// chunk, retaining its stream and staging lease until the caller exits.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := client.UploadArchive(ctx)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: open the archive upload: %w", err)
	}
	stagingID, err := uploadArchive(ctx, stream, req.Archive, opts)
	if err != nil {
		return nil, err
	}

	applyReq.StagingId = stagingID
	progress, err := client.ApplyData(ctx, applyReq)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: start the node-side apply: %w", err)
	}
	outcome, err := collectApplyProgress(progress)
	if err != nil {
		return outcome, err
	}
	if outcome.HasProblems {
		return outcome, fmt.Errorf("cpanel migration: data transfer completed with %d problem(s)", len(outcome.Problems))
	}
	return outcome, nil
}
