package staticsite

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TicketPrefix starts every deploy ticket, so a ticket is told apart from
// the panel's other credentials before anything is looked up.
const TicketPrefix = "phsd_"

const (
	// ticketUploadTime is how long a ticket uploads and finishes.
	ticketUploadTime = time.Hour
	// ticketReadTime is how long after opening a ticket reads the state.
	ticketReadTime = 24 * time.Hour
	// MaxOpenTickets is how many tickets that still upload an account holds.
	MaxOpenTickets = 10
	// maxNoteRunes is the length of static_deploys.note.
	maxNoteRunes = 200
	// maxBufferedSlices bounds the slices held in memory at once by the
	// whole process, so uploads take at most this many times SliceBytes.
	maxBufferedSlices = 8
	// UploadCapacityRetry is how long a slice refused for want of memory
	// waits before it is sent again.
	UploadCapacityRetry = 5 * time.Second
)

// Error codes a deploy ends with before it is finished.
const (
	CancelledCode  = "cancelled"
	UploadLostCode = "upload_lost"
)

// sliceMemory holds a place for each slice read into memory. It is shared
// by every Deploys of the process, as the panel serves the ticket routes
// on more than one listener.
var sliceMemory = make(chan struct{}, maxBufferedSlices)

var (
	ErrStaticSiteOff      = errors.New("static hosting is off for this domain")
	ErrAccountSuspended   = errors.New("the account is suspended")
	ErrTooManyOpenDeploys = errors.New("the account has too many open deploy tickets")
	ErrInvalidNote        = errors.New("a deploy note is at most 200 characters")
	// ErrInvalidTicket: no deploy with this id has this ticket. It is the
	// same for a wrong ticket, another deploy's ticket and an unknown id.
	ErrInvalidTicket = errors.New("invalid deploy ticket")
	// ErrTicketExpired: the ticket no longer allows the call: it uploads
	// for an hour and until finish, and reads for a day.
	ErrTicketExpired   = errors.New("the deploy ticket expired")
	ErrDeployNotFound  = errors.New("static deploy not found")
	ErrInvalidRange    = errors.New("the slice range cannot exist")
	ErrSliceTooLarge   = errors.New("a slice is at most 16 MiB")
	ErrArchiveTooLarge = errors.New("the archive is larger than the limit")
	// ErrSliceLength: the body is not as long as its range.
	ErrSliceLength          = errors.New("the slice body does not match its range")
	ErrArchiveRangeGap      = errors.New("the slice does not continue what the node holds")
	ErrArchiveTotalMismatch = errors.New("the archive total differs from the first slice")
	// ErrUploadCapacity: the panel holds as many slices in memory as it
	// takes; the slice is sent again after UploadCapacityRetry.
	ErrUploadCapacity = errors.New("too many slices are being uploaded")
	// ErrNodeRefused: the node refused the slice for a reason of its own.
	ErrNodeRefused      = errors.New("the node refused the slice")
	ErrUploadIncomplete = errors.New("the archive is not uploaded whole")
	ErrInvalidSHA256    = errors.New("the archive hash is not a SHA-256")
	ErrAlreadyFinished  = errors.New("the deploy was finished with another hash")
)

// EndedError reports a deploy that ended before finish, with the code it
// ended with.
type EndedError struct{ Code string }

func (e *EndedError) Error() string { return "the deploy ended: " + e.Code }

// Deploys opens deploys, receives their archives and finishes them. Lock
// order, shared with Service: the domain's static_sites row, the account
// row, domain rows, deploy rows.
type Deploys struct {
	db          *sql.DB
	dialSites   SiteDialer
	staleAfter  time.Duration
	nodeTimeout time.Duration
	now         func() time.Time
}

// NewDeploys builds the deploy service. A nil dialer reads as a node that
// does not answer; staleAfter is the heartbeat age after which a node's
// capabilities no longer count.
func NewDeploys(db *sql.DB, sites SiteDialer, staleAfter time.Duration) *Deploys {
	return &Deploys{db: db, dialSites: sites, staleAfter: staleAfter, nodeTimeout: defaultNodeTimeout, now: time.Now}
}

// OpenInput is who opens a deploy of which domain.
type OpenInput struct {
	Domain *models.Domain
	Note   string
	// Source is models.StaticDeploySourceSession or ...APIToken.
	Source    string
	CreatedBy uuid.UUID
	// APITokenID is the token that opened the deploy; revoking it ends
	// the deploy.
	APITokenID *uuid.UUID
}

// DeployState is the state of one deploy as its ticket and its account
// read it.
type DeployState struct {
	ID            uuid.UUID    `json:"id"`
	State         string       `json:"state"`
	ReceivedBytes int64        `json:"received_bytes"`
	TotalBytes    int64        `json:"total_bytes"`
	Files         int          `json:"files"`
	Bytes         int64        `json:"bytes"`
	Skipped       int          `json:"skipped"`
	Notices       []string     `json:"notices"`
	Note          string       `json:"note"`
	Error         *DeployError `json:"error"`
	Limits        Limits       `json:"limits"`
	CreatedAt     time.Time    `json:"created_at"`
}

// DeployError is why a deploy failed; Line is the line of pidgin.toml, or 0.
type DeployError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Line    int    `json:"line"`
}

// newTicket returns a new ticket and its SHA-256.
func newTicket() (string, models.TicketHash, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate deploy ticket: %w", err)
	}
	ticket := TicketPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(ticket))
	return ticket, sum[:], nil
}

// Limits returns the limits a deploy gets now.
func (d *Deploys) Limits(ctx context.Context) (Limits, error) {
	return LoadLimits(ctx, repo.NewSystemSettingsRepo(d.db))
}

// Open opens a deploy of in.Domain and returns it with its ticket, which
// exists nowhere else: the panel keeps only its hash. The domain must
// have static hosting on and its account an active place on a node that
// serves static sites, and the account may hold MaxOpenTickets tickets
// that still upload.
func (d *Deploys) Open(ctx context.Context, in OpenInput) (*models.StaticDeploy, string, error) {
	if utf8.RuneCountInString(in.Note) > maxNoteRunes {
		return nil, "", ErrInvalidNote
	}
	site, err := repo.NewStaticSiteRepo(d.db).Find(ctx, in.Domain.ID)
	if err != nil {
		return nil, "", err
	}
	if site == nil {
		return nil, "", ErrStaticSiteOff
	}
	account, err := loadAccount(ctx, d.db, in.Domain)
	if err != nil {
		return nil, "", err
	}
	if account.Status != models.StatusActive {
		return nil, "", ErrAccountSuspended
	}
	now := d.now()
	if !nodeServesStaticSites(ctx, d.db, account, now, d.staleAfter) {
		return nil, "", ErrNodeUnsupported
	}
	ticket, hash, err := newTicket()
	if err != nil {
		return nil, "", err
	}
	dep := &models.StaticDeploy{
		DomainID:        in.Domain.ID,
		AccountID:       in.Domain.AccountID,
		TicketHash:      hash,
		TicketExpiresAt: now.Add(ticketUploadTime),
		StatusExpiresAt: now.Add(ticketReadTime),
		Note:            in.Note,
		Source:          in.Source,
		APITokenID:      in.APITokenID,
	}
	if in.CreatedBy != uuid.Nil {
		dep.CreatedBy = &in.CreatedBy
	}
	err = inTx(ctx, d.db, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, in.Domain.ID)
		if err != nil {
			return err
		}
		if site == nil {
			return ErrStaticSiteOff
		}
		// The account row is what makes the count below exact: every
		// opening of the account waits here for the one before.
		locked, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, in.Domain.AccountID)
		if err != nil {
			return fmt.Errorf("lock account of %s: %w", in.Domain.Name, err)
		}
		if locked == nil {
			return ErrDomainGone
		}
		if locked.Status != models.StatusActive {
			return ErrAccountSuspended
		}
		domain, err := repo.NewDomainRepo(tx).FindByID(ctx, in.Domain.ID)
		if err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		deploys := repo.NewStaticDeployRepo(tx)
		open, err := deploys.CountOpenTickets(ctx, in.Domain.AccountID, now)
		if err != nil {
			return err
		}
		if open >= MaxOpenTickets {
			return ErrTooManyOpenDeploys
		}
		return deploys.Insert(ctx, dep)
	})
	if err != nil {
		return nil, "", err
	}
	return dep, ticket, nil
}

// Authorize returns deploy id when ticket is its ticket and still allows
// the call: reading for a day after opening, or, with write, uploading
// for an hour and until finish. A suspended account's tickets do nothing.
// When the API token that opened the deploy is gone, the deploy ends with
// CancelledCode and the ticket is invalid for good.
func (d *Deploys) Authorize(ctx context.Context, id uuid.UUID, ticket string, write bool) (*models.StaticDeploy, error) {
	if !strings.HasPrefix(ticket, TicketPrefix) {
		return nil, ErrInvalidTicket
	}
	sum := sha256.Sum256([]byte(ticket))
	dep, err := repo.NewStaticDeployRepo(d.db).FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if dep == nil || subtle.ConstantTimeCompare(dep.TicketHash, sum[:]) != 1 {
		return nil, ErrInvalidTicket
	}
	if dep.APITokenID != nil {
		token, err := repo.NewAPITokenRepo(d.db).FindByID(ctx, *dep.APITokenID)
		if err != nil {
			return nil, fmt.Errorf("look up the token of deploy %s: %w", dep.ID, err)
		}
		if token == nil {
			if err := d.end(ctx, dep, CancelledCode, "The API token that opened this deploy was revoked."); err != nil {
				return nil, err
			}
			return nil, ErrInvalidTicket
		}
	}
	account, err := repo.NewAccountRepo(d.db).FindByID(ctx, dep.AccountID)
	if err != nil {
		return nil, fmt.Errorf("load account of deploy %s: %w", dep.ID, err)
	}
	if account == nil {
		return nil, ErrInvalidTicket
	}
	if account.Status != models.StatusActive {
		return nil, ErrAccountSuspended
	}
	now := d.now()
	if !now.Before(dep.StatusExpiresAt) {
		return nil, ErrTicketExpired
	}
	if write {
		if err := uploadable(dep, now); err != nil {
			return nil, err
		}
	}
	return dep, nil
}

// Get returns deploy id.
func (d *Deploys) Get(ctx context.Context, id uuid.UUID) (*models.StaticDeploy, error) {
	dep, err := repo.NewStaticDeployRepo(d.db).FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if dep == nil {
		return nil, ErrDeployNotFound
	}
	return dep, nil
}

// ActingUser is who a ticket call acts for: the user who opened the
// deploy, or, once that user is gone, the account's own user.
func (d *Deploys) ActingUser(ctx context.Context, dep *models.StaticDeploy) (uuid.UUID, error) {
	if dep.CreatedBy != nil {
		return *dep.CreatedBy, nil
	}
	account, err := repo.NewAccountRepo(d.db).FindByID(ctx, dep.AccountID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("load account of deploy %s: %w", dep.ID, err)
	}
	if account == nil {
		return uuid.Nil, ErrDeployNotFound
	}
	return account.UserID, nil
}

// uploadable reports whether dep still takes slices at now.
func uploadable(dep *models.StaticDeploy, now time.Time) error {
	switch {
	case dep.FinishSeq != nil:
		return ErrTicketExpired
	case dep.State == models.StaticDeployFailed:
		return &EndedError{Code: dep.ErrorCode}
	case dep.State != models.StaticDeployPending && dep.State != models.StaticDeployUploading:
		return ErrTicketExpired
	case !now.Before(dep.TicketExpiresAt):
		return ErrTicketExpired
	}
	return nil
}

// end fails a deploy that has not ended, holding its site as whoever ends
// a deploy does.
func (d *Deploys) end(ctx context.Context, dep *models.StaticDeploy, code, message string) error {
	return inTx(ctx, d.db, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, dep.DomainID); err != nil {
			return err
		}
		_, err := repo.NewStaticDeployRepo(tx).Fail(ctx, dep.ID, code, message)
		return err
	})
}

// State reads the state of dep. While it uploads, the received bytes are
// what the node holds, which is where an interrupted upload goes on; a
// node that does not answer leaves the panel's record.
func (d *Deploys) State(ctx context.Context, dep *models.StaticDeploy) (*DeployState, error) {
	limits, err := d.Limits(ctx)
	if err != nil {
		return nil, err
	}
	st := &DeployState{
		ID: dep.ID, State: dep.State, ReceivedBytes: dep.ReceivedBytes, TotalBytes: dep.TotalBytes,
		Files: dep.Files, Bytes: dep.Bytes, Skipped: dep.Skipped, Notices: dep.Notices, Note: dep.Note,
		Limits: limits, CreatedAt: dep.CreatedAt.UTC(),
	}
	if st.Notices == nil {
		st.Notices = []string{}
	}
	if dep.ErrorCode != "" {
		st.Error = &DeployError{Code: dep.ErrorCode, Message: dep.ErrorMessage, Line: dep.ErrorLine}
	}
	if dep.State == models.StaticDeployUploading && dep.StagingID != "" {
		staged, found, err := d.stagedOn(ctx, dep)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "static deploy state: node did not answer", "deploy_id", dep.ID, "error", err)
		case found && staged <= dep.TotalBytes:
			st.ReceivedBytes = staged
		}
	}
	return st, nil
}

// stagedOn asks the node how much of dep's archive it holds.
func (d *Deploys) stagedOn(ctx context.Context, dep *models.StaticDeploy) (int64, bool, error) {
	client, closeClient, err := d.dial(ctx, dep)
	if err != nil {
		return 0, false, err
	}
	defer closeQuietly(ctx, closeClient)
	return d.staged(ctx, client, dep)
}

func (d *Deploys) staged(ctx context.Context, client agentv1.SiteServiceClient, dep *models.StaticDeploy) (int64, bool, error) {
	if dep.StagingID == "" {
		return 0, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, d.nodeTimeout)
	defer cancel()
	resp, err := client.GetUploadStatus(ctx, &agentv1.GetSiteUploadStatusRequest{
		TenantId: dep.AccountID.String(), StagingId: dep.StagingID,
	})
	if status.Code(err) == codes.NotFound {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !resp.GetFound() {
		return 0, false, nil
	}
	if resp.GetBytes() > uint64(MaxArchiveBytes) {
		return 0, false, fmt.Errorf("the node reports an implausible archive of %d bytes", resp.GetBytes())
	}
	return int64(resp.GetBytes()), true, nil // #nosec G115 -- bounded above
}

// dial opens the SiteService of the node that holds dep's account.
func (d *Deploys) dial(ctx context.Context, dep *models.StaticDeploy) (agentv1.SiteServiceClient, func() error, error) {
	account, err := repo.NewAccountRepo(d.db).FindByID(ctx, dep.AccountID)
	if err != nil {
		return nil, nil, fmt.Errorf("load account of deploy %s: %w", dep.ID, err)
	}
	if account == nil || account.NodeID == nil || d.dialSites == nil {
		return nil, nil, ErrNodeUnavailable
	}
	client, closeClient, err := d.dialSites(ctx, *account.NodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	}
	return client, closeClient, nil
}

func closeQuietly(ctx context.Context, closeClient func() error) {
	if err := closeClient(); err != nil {
		slog.WarnContext(ctx, "static deploy: close site client", "error", err)
	}
}

// Upload sends one slice of deploy id's archive to the node and returns
// how much of the archive the node holds. The slice is read whole before
// the deploy is locked, so a slow client never holds the lock; the lock
// covers only the node's write. A slice the node holds already is
// accepted without sending it again. A node that lost the archive ends
// the deploy with UploadLostCode.
func (d *Deploys) Upload(ctx context.Context, id uuid.UUID, span cpanel.ArchiveRange, body io.Reader) (int64, error) {
	if span.Validate() != nil {
		return 0, ErrInvalidRange
	}
	if span.End-span.Start > SliceBytes {
		return 0, ErrSliceTooLarge
	}
	select {
	case sliceMemory <- struct{}{}:
		defer func() { <-sliceMemory }()
	default:
		return 0, ErrUploadCapacity
	}
	limits, err := d.Limits(ctx)
	if err != nil {
		return 0, err
	}
	if span.Total > limits.ArchiveBytes {
		return 0, ErrArchiveTooLarge
	}
	data := make([]byte, span.End-span.Start)
	if _, err := io.ReadFull(body, data); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrSliceLength, err)
	}
	if extra, err := io.CopyN(io.Discard, body, 1); extra > 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return 0, ErrSliceLength
	}

	dep, err := repo.NewStaticDeployRepo(d.db).FindByID(ctx, id)
	if err != nil {
		return 0, err
	}
	if dep == nil {
		return 0, ErrDeployNotFound
	}
	client, closeClient, err := d.dial(ctx, dep)
	if err != nil {
		return 0, err
	}
	defer closeQuietly(ctx, closeClient)

	var (
		received int64
		lost     bool
	)
	err = repo.NewStaticDeployRepo(d.db).WithUpload(ctx, id, func(cur *models.StaticDeploy) error {
		if err := uploadable(cur, d.now()); err != nil {
			return err
		}
		if cur.TotalBytes != 0 && cur.TotalBytes != span.Total {
			return ErrArchiveTotalMismatch
		}
		staged, found, err := d.staged(ctx, client, cur)
		if err != nil {
			return nodeError(err)
		}
		if !found {
			lost = true
			markLost(cur)
			return nil
		}
		switch {
		case staged > span.Total:
			return ErrArchiveTotalMismatch
		case span.Start > staged:
			return fmt.Errorf("%w: the node holds %d bytes and the slice starts at %d", ErrArchiveRangeGap, staged, span.Start)
		case span.End <= staged:
			// A repeat after a lost answer: the node has it already.
			cur.ReceivedBytes = staged
			received = staged
			return nil
		}
		slot, err := d.send(ctx, client, cur, span, data)
		if err != nil {
			if cur.StagingID != "" && status.Code(err) == codes.NotFound {
				lost = true
				markLost(cur)
				return nil
			}
			return nodeError(err)
		}
		cur.State = models.StaticDeployUploading
		cur.StagingID = slot
		cur.TotalBytes = span.Total
		cur.ReceivedBytes = span.End
		received = span.End
		return nil
	})
	if err != nil {
		return 0, err
	}
	if lost {
		return 0, &EndedError{Code: UploadLostCode}
	}
	return received, nil
}

func markLost(dep *models.StaticDeploy) {
	dep.State = models.StaticDeployFailed
	dep.ErrorCode = UploadLostCode
	dep.ErrorMessage = "The server no longer holds the uploaded archive. Open a new deploy."
}

// send streams data, the slice span of dep's archive, into dep's slot.
func (d *Deploys) send(ctx context.Context, client agentv1.SiteServiceClient, dep *models.StaticDeploy, span cpanel.ArchiveRange, data []byte) (string, error) {
	// Cancelling releases the node from a stream this side gave up on.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.UploadArchive(ctx)
	if err != nil {
		return "", fmt.Errorf("open the archive upload: %w", err)
	}
	return cpanel.UploadArchiveSlice(ctx, siteArchiveStream{stream}, bytes.NewReader(data), dep.AccountID.String(), dep.StagingID, span)
}

// nodeError sorts a node's answer to a slice: no answer, no SiteService,
// or a refusal of its own.
func nodeError(err error) error {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	case codes.Unimplemented:
		return fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	}
	return fmt.Errorf("%w: %w", ErrNodeRefused, err)
}

// siteArchiveStream adapts the SiteService upload stream to the panel's
// archive sender.
type siteArchiveStream struct {
	stream agentv1.SiteService_UploadArchiveClient
}

func (s siteArchiveStream) Send(c cpanel.ArchiveChunk) error {
	return s.stream.Send(&agentv1.UploadSiteArchiveRequest{
		TenantId: c.TenantID, StagingId: c.StagingID, Offset: c.Offset, Data: c.Data, MaxBytes: c.MaxBytes,
	})
}

func (s siteArchiveStream) CloseAndRecv() (string, uint64, error) {
	resp, err := s.stream.CloseAndRecv()
	if err != nil {
		return "", 0, err
	}
	return resp.GetStagingId(), resp.GetBytesWritten(), nil
}

// Finish starts deploy id once its archive is uploaded whole, with sum,
// the SHA-256 the node checks the archive against. It asks the node
// nothing: an unreachable node is retried by whoever applies the deploy.
// Finishing again with the same hash succeeds and changes nothing. A site
// turned off or a domain removed ends the deploy with SiteRemovedCode.
func (d *Deploys) Finish(ctx context.Context, id uuid.UUID, sum []byte) error {
	if len(sum) != sha256.Size {
		return ErrInvalidSHA256
	}
	dep, err := repo.NewStaticDeployRepo(d.db).FindByID(ctx, id)
	if err != nil {
		return err
	}
	if dep == nil {
		return ErrDeployNotFound
	}
	removed := false
	err = inTx(ctx, d.db, func(tx *sql.Tx) error {
		// The site first: finish order is the order of finish_seq only
		// while every finish of the site holds this row (see
		// StaticDeployRepo).
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, dep.DomainID)
		if err != nil {
			return err
		}
		deploys := repo.NewStaticDeployRepo(tx)
		cur, err := deploys.FindForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrDeployNotFound
		}
		if cur.FinishSeq != nil {
			if bytes.Equal(cur.ArchiveSHA256, sum) {
				return nil
			}
			return ErrAlreadyFinished
		}
		if err := uploadable(cur, d.now()); err != nil {
			return err
		}
		domain, err := repo.NewDomainRepo(tx).FindByID(ctx, cur.DomainID)
		if err != nil {
			return err
		}
		if site == nil || domain == nil || domain.Status == models.DomainStatusDeleted {
			removed = true
			_, err := deploys.Fail(ctx, id, SiteRemovedCode, "The domain no longer has static hosting.")
			return err
		}
		if cur.TotalBytes == 0 || cur.ReceivedBytes < cur.TotalBytes {
			return ErrUploadIncomplete
		}
		return deploys.MarkFinished(ctx, id, sum)
	})
	if err != nil {
		return err
	}
	if removed {
		return &EndedError{Code: SiteRemovedCode}
	}
	return nil
}

func loadAccount(ctx context.Context, db *sql.DB, d *models.Domain) (*models.Account, error) {
	account, err := repo.NewAccountRepo(db).FindByID(ctx, d.AccountID)
	if err != nil {
		return nil, fmt.Errorf("load account of %s: %w", d.Name, err)
	}
	if account == nil {
		return nil, fmt.Errorf("account of %s: %w", d.Name, sql.ErrNoRows)
	}
	return account, nil
}

// nodeServesStaticSites reports whether the account's node reported the
// capability on a heartbeat fresher than staleAfter. Any doubt reads as no.
func nodeServesStaticSites(ctx context.Context, db *sql.DB, account *models.Account, now time.Time, staleAfter time.Duration) bool {
	if account.NodeID == nil {
		return false
	}
	health, err := repo.NewNodeHealthRepo(db).Get(ctx, *account.NodeID)
	if err != nil || health.IsStale(now, staleAfter) {
		return false
	}
	return health.HasCapability(models.StaticSitesCapability)
}

func inTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "static deploy: roll back", "error", err)
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
