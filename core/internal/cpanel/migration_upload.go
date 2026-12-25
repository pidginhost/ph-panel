package cpanel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	// ErrArchiveUploadNotAccepted reports a job that is not waiting for an
	// operator's archive: a remote-source job has the node fetch its own, and
	// a job past staging has one already.
	ErrArchiveUploadNotAccepted = errors.New("cpanel migration: this job is not accepting an archive upload")
	// ErrArchiveRangeGap reports a range that does not continue what the node
	// already holds. Writing it would leave a hole in the middle of the
	// tarball, which is not a short file the node can notice but a corrupt one
	// that fails hours later during extraction.
	ErrArchiveRangeGap      = errors.New("cpanel migration: the archive range does not continue the staged archive")
	ErrArchiveTotalMismatch = errors.New("cpanel migration: the archive total differs from the staged archive")
)

// ArchiveRange is one slice of an uploaded archive, as a Content-Range header
// describes it. End is exclusive.
type ArchiveRange struct {
	Start int64
	End   int64
	Total int64
}

// contentRange matches the one form an archive upload accepts. A wildcard
// total ("bytes 0-99/*") is deliberately refused: the node needs the
// finished size up front to size the slot, and a range with no total cannot
// supply it.
var contentRange = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+)$`)

// ParseContentRange reads an RFC 9110 Content-Range into a half-open range.
// The header's end is inclusive; every offset inside the panel is exclusive.
func ParseContentRange(header string) (ArchiveRange, error) {
	match := contentRange.FindStringSubmatch(header)
	if match == nil {
		return ArchiveRange{}, fmt.Errorf("content-range %q is not \"bytes start-end/total\"", header)
	}
	start, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return ArchiveRange{}, err
	}
	last, err := strconv.ParseInt(match[2], 10, 64)
	if err != nil {
		return ArchiveRange{}, err
	}
	total, err := strconv.ParseInt(match[3], 10, 64)
	if err != nil {
		return ArchiveRange{}, err
	}
	return ArchiveRange{Start: start, End: last + 1, Total: total}, nil
}

// Validate reports whether the range describes a slice that can exist. The
// HTTP layer calls it so operator input is answered with a refusal rather than
// falling through to the service's generic failure, which is a 500.
func (r ArchiveRange) Validate() error {
	if r.Total <= 0 {
		return errors.New("cpanel migration: the archive size must be positive")
	}
	if r.Start < 0 || r.End <= r.Start || r.End > r.Total {
		return fmt.Errorf("cpanel migration: range %d-%d is outside a %d byte archive", r.Start, r.End, r.Total)
	}
	return nil
}

// StagedArchiveOffset reports how much of the archive the node already holds,
// which is where a resumed upload continues from.
//
// The node is asked rather than the job row: the node is what actually holds
// the bytes, and a counter on the panel could disagree with it after any
// interrupted write.
func (s *MigrationService) StagedArchiveOffset(ctx context.Context, job *models.CpanelMigration) (int64, error) {
	if job.StagingID == "" {
		// Nothing staged and no slot to ask about. Dialling a node to be told
		// zero would be a round trip for a fact the row already carries.
		return 0, nil
	}
	client, closeConn, err := s.dialNode(ctx, job)
	if err != nil {
		return 0, err
	}
	defer closeConn() //nolint:errcheck

	callCtx, cancel := context.WithTimeout(ctx, nodeCallTimeout)
	defer cancel()
	status, err := client.GetStagingStatus(callCtx, &agentv1.GetStagingStatusRequest{StagingId: job.StagingID})
	if err != nil {
		return 0, fmt.Errorf("cpanel migration: read the staged archive size: %w", err)
	}
	staged := status.GetArchiveBytes()
	if staged > 1<<62 {
		return 0, errors.New("cpanel migration: the node reported an implausible staged size")
	}
	return int64(staged), nil // #nosec G115 -- bounded above
}

// UploadArchiveRange forwards one slice of an operator's archive to the
// destination node and returns the slot it landed in.
//
// The panel is a conduit. It reads a chunk, forwards it and discards it, so an
// archive larger than the panel's memory is not a special case; nothing about
// the archive is kept here except the slot id on the job row, which is what
// lets a dropped upload resume.
// The caller must hold the job's upload lock and persist its staging fields
// and phase after success, so another request cannot race the offset check or
// slot creation.
func (s *MigrationService) UploadArchiveRange(
	ctx context.Context,
	job *models.CpanelMigration,
	body io.Reader,
	span ArchiveRange,
) (string, error) {
	if job == nil {
		return "", errors.New("cpanel migration: no job to upload to")
	}
	if job.SourceKind != models.CpanelMigrationSourceUpload ||
		job.IsTerminal() ||
		job.Phase != models.CpanelMigrationPhaseStaging || job.NodeID == nil {
		return "", ErrArchiveUploadNotAccepted
	}
	if err := span.Validate(); err != nil {
		return "", err
	}
	if job.ArchiveBytes != 0 && span.Total != job.ArchiveBytes {
		return "", ErrArchiveTotalMismatch
	}

	// Checked before the body is touched: a range that cannot be written is
	// refused without pulling a gigabyte through the panel first.
	staged, err := s.StagedArchiveOffset(ctx, job)
	if err != nil {
		return "", err
	}
	if span.Start > staged {
		return "", fmt.Errorf("%w: the node holds %d bytes and the range starts at %d",
			ErrArchiveRangeGap, staged, span.Start)
	}
	if staged > span.Total {
		return "", ErrArchiveTotalMismatch
	}

	client, closeConn, err := s.dialNode(ctx, job)
	if err != nil {
		return "", err
	}
	defer closeConn() //nolint:errcheck

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.UploadArchive(ctx)
	if err != nil {
		return "", fmt.Errorf("cpanel migration: open the archive upload: %w", err)
	}
	slot, err := uploadArchive(ctx, stream, body, uploadOptions{
		StagingID:    job.StagingID,
		TenantID:     TenantIDForJob(job.ID).String(),
		TotalBytes:   span.Total,
		ResumeOffset: span.Start,
		PartialEnd:   span.End,
	})
	if err != nil {
		return "", err
	}

	// Recorded on the first slice: the id only ever leaves the node in this
	// response, and a job that loses it can neither resume nor be parsed.
	if job.StagingID == "" {
		job.StagingID = slot
		job.ArchiveBytes = span.Total
	}
	// Physical size alone is not acceptance: a failed final request may have
	// written every byte before its read or acknowledgement failed.
	if span.End == span.Total {
		job.Phase = nextPhase(job, job.Phase)
	}
	return slot, nil
}
