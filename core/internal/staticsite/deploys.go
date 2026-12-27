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
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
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
	// maxSlicesPerAccount is the share of those one account may hold, so
	// one account cannot keep the others waiting.
	maxSlicesPerAccount = 2
	// UploadCapacityRetry is how long a slice refused for want of memory
	// waits before it is sent again.
	UploadCapacityRetry = 5 * time.Second
	// MinSlicePace is the slowest a slice body may arrive, in bytes a
	// second: 256 kbit/s, which a poor mobile line still makes. A 16 MiB
	// slice gets about nine minutes; on a slow line smaller slices hold
	// their place for less time and lose less when cut off.
	MinSlicePace = 32 << 10
	// sliceReadAllowance is added to every slice's read time for the
	// connection's own start.
	sliceReadAllowance = 30 * time.Second
	// defaultNodeWriteTime bounds writing one slice to the node, and so
	// how long the deploy row stays locked for it.
	defaultNodeWriteTime = time.Minute
)

// SliceReadTime is how long a slice body of length bytes may take to
// arrive before it is cut off.
func SliceReadTime(length int64) time.Duration {
	return sliceReadAllowance + time.Duration(length)*time.Second/MinSlicePace
}

// Error codes a deploy ends with before it is finished.
const (
	CancelledCode  = "cancelled"
	UploadLostCode = "upload_lost"
)

// Error codes a finished deploy ends with, besides SiteRemovedCode and the
// codes of the node's own refusals.
const (
	NodeUnreachableCode   = "node_unreachable"
	NodeUnsupportedCode   = "node_unsupported"
	VhostNotConfirmedCode = "vhost_not_confirmed"
	AccountSuspendedCode  = "account_suspended"
	LimitExceededCode     = "limit_exceeded"
	// DeployRefusedCode stands in for a refusal the node gave no code.
	DeployRefusedCode = "deploy_refused"
)

// Error codes of an activation, besides those of a deploy.
const (
	NodeUnavailableCode = "node_unavailable"
	ReleaseMissingCode  = "release_missing"
	InternalErrorCode   = "internal_error"
	// RevisionIncompleteCode: an earlier version lacks files. Nothing was
	// changed; it can be made live all the same.
	RevisionIncompleteCode = "revision_incomplete"
)

// slicePlaces holds a place for each slice read into memory. It is shared
// by every Deploys of the process, as the panel serves the ticket routes
// on more than one listener; each panel process has its own.
var slicePlaces = newUploadSlots(maxBufferedSlices, maxSlicesPerAccount)

// uploadSlots counts the slices held in memory: in all, per account, and
// one per deploy.
type uploadSlots struct {
	mu         sync.Mutex
	total      int
	perAccount int
	used       int
	accounts   map[uuid.UUID]int
	deploys    map[uuid.UUID]bool
}

func newUploadSlots(total, perAccount int) *uploadSlots {
	return &uploadSlots{total: total, perAccount: perAccount, accounts: map[uuid.UUID]int{}, deploys: map[uuid.UUID]bool{}}
}

// acquire takes a place for a slice of deploy, of account. A deploy that
// holds one already gives repo.ErrUploadBusy, a full account or process
// ErrUploadCapacity. release gives the place back; calling it again does
// nothing.
func (s *uploadSlots) acquire(deploy, account uuid.UUID) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.deploys[deploy]:
		return nil, repo.ErrUploadBusy
	case s.accounts[account] >= s.perAccount, s.used >= s.total:
		return nil, ErrUploadCapacity
	}
	s.deploys[deploy] = true
	s.accounts[account]++
	s.used++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.deploys, deploy)
			if s.accounts[account]--; s.accounts[account] <= 0 {
				delete(s.accounts, account)
			}
			s.used--
		})
	}, nil
}

func (s *uploadSlots) inUse() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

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
	// ErrUploadCapacity: the panel, or the account, holds as many slices
	// in memory as it may; the slice is sent again after
	// UploadCapacityRetry.
	ErrUploadCapacity = errors.New("too many slices are being uploaded")
	// ErrSliceTooSlow: the body arrived slower than MinSlicePace allows.
	ErrSliceTooSlow = errors.New("the slice arrived too slowly")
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
	// nodeWriteTime bounds the node's part of one slice, apart from the
	// client's: reading the body has its own limit.
	nodeWriteTime time.Duration
	// wake starts the runner's next look for work.
	wake func()
	now  func() time.Time
}

// NewDeploys builds the deploy service. A nil dialer reads as a node that
// does not answer; staleAfter is the heartbeat age after which a node's
// capabilities no longer count.
func NewDeploys(db *sql.DB, sites SiteDialer, staleAfter time.Duration) *Deploys {
	return &Deploys{
		db: db, dialSites: sites, staleAfter: staleAfter,
		nodeTimeout: defaultNodeTimeout, nodeWriteTime: defaultNodeWriteTime, now: time.Now,
	}
}

// WithNodeWriteTime sets how long the node may take to write one slice.
func (d *Deploys) WithNodeWriteTime(limit time.Duration) *Deploys {
	d.nodeWriteTime = limit
	return d
}

// WithWake sets what a finish calls once its deploy waits to be applied.
// Without it the runner finds the deploy at its next tick.
func (d *Deploys) WithWake(wake func()) *Deploys {
	d.wake = wake
	return d
}

// Wake makes the runner look for work now, when WithWake named one.
func (d *Deploys) Wake() {
	if d != nil && d.wake != nil {
		d.wake()
	}
}

// OpenInput is who opens a deploy of which domain.
type OpenInput struct {
	Domain *models.Domain
	Note   string
	// Source identifies a session, API token or service credential.
	Source    string
	CreatedBy uuid.UUID
	// APITokenID is the token that opened the deploy; revoking it ends
	// the deploy.
	APITokenID *uuid.UUID
	Issuer     *ServiceIssuer
	Size       int64
	SHA256     []byte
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
	// Paths are some of the files a version with RevisionIncompleteCode
	// lacks, and Count is how many it lacks; it may be 0.
	Paths []string `json:"paths,omitempty"`
	Count int      `json:"count,omitempty"`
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
	if account.EffectiveStatus() != models.StatusActive {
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
		TotalBytes:      in.Size,
		ArchiveSHA256:   in.SHA256,
	}
	if in.CreatedBy != uuid.Nil {
		dep.CreatedBy = &in.CreatedBy
	}
	err = inTx(ctx, d.db, func(tx *sql.Tx) error {
		if in.Source == models.StaticDeploySourceService {
			if in.Issuer == nil {
				return ErrInvalidIssuer
			}
			if err := in.Issuer.Lock(ctx, tx, in.Domain.AccountID); err != nil {
				return err
			}
			dep.ServiceCredentialID = &in.Issuer.CredentialID
		}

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
		if locked.EffectiveStatus() != models.StatusActive {
			return ErrAccountSuspended
		}
		domain, err := repo.NewDomainRepo(tx).FindByID(ctx, in.Domain.ID)
		if err != nil {
			return err
		}
		if domain == nil || domain.AccountID != locked.ID || domain.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		// A transfer can revoke a token between the middleware and this lock.
		if in.Source == models.StaticDeploySourceAPIToken {
			if err := lockDeployToken(ctx, tx, in.APITokenID, locked.UserID); err != nil {
				return err
			}
		}
		if err := service.CheckStaticDeployLimits(ctx, tx, locked); err != nil {
			return err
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
// When the API token that opened the deploy is gone (revoked, or deleted
// once expired), the ticket is invalid for good, and a deploy not yet
// finished ends with CancelledCode.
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
			// Revoking the token takes back what it may still do: upload.
			// A deploy whose finish was accepted is applied all the same.
			if dep.State == models.StaticDeployPending || dep.State == models.StaticDeployUploading {
				if err := d.end(ctx, dep, CancelledCode, "The API token that opened this deploy was revoked."); err != nil {
					return nil, err
				}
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
	if account.EffectiveStatus() != models.StatusActive {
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

// end fails a deploy that has not been finished, holding its site first,
// as a finish does. One that an upload holds is left as it is, without an
// error: the next use of its ticket ends it.
func (d *Deploys) end(ctx context.Context, dep *models.StaticDeploy, code, message string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTime)
	defer cancel()
	err := inTx(ctx, d.db, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, dep.DomainID); err != nil {
			return err
		}
		deploys := repo.NewStaticDeployRepo(tx)
		// An upload holds the deploy until the node has the slice. Waiting
		// for it would hold the site as long.
		if _, err := deploys.FindForUpdate(ctx, dep.ID); err != nil {
			return err
		}
		_, err := deploys.Fail(ctx, dep.ID, code, message)
		return err
	})
	if errors.Is(err, repo.ErrUploadBusy) {
		return nil
	}
	return err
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
// how much of the archive the node holds. The slice takes a place in
// memory (one per deploy, two per account, eight per process) before its
// body is read, and is read whole before the deploy is locked, so a slow
// client never holds the lock; the lock covers only the node's write,
// which has its own time limit. A slice the node holds already is accepted
// without sending it again. A node that lost the archive ends the deploy
// with UploadLostCode, and a domain removed or a site turned off with
// SiteRemovedCode.
func (d *Deploys) Upload(ctx context.Context, id uuid.UUID, span cpanel.ArchiveRange, body io.Reader) (int64, error) {
	if span.Validate() != nil {
		return 0, ErrInvalidRange
	}
	if span.End-span.Start > SliceBytes {
		return 0, ErrSliceTooLarge
	}
	dep, err := d.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	limits, err := d.Limits(ctx)
	if err != nil {
		return 0, err
	}
	if span.Total > limits.ArchiveBytes {
		return 0, ErrArchiveTooLarge
	}
	release, err := slicePlaces.acquire(dep.ID, dep.AccountID)
	if err != nil {
		return 0, err
	}
	defer release()
	data := make([]byte, span.End-span.Start)
	if _, err := io.ReadFull(body, data); err != nil {
		return 0, readError(err)
	}
	extra, err := io.CopyN(io.Discard, body, 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, readError(err)
	}
	if extra > 0 {
		return 0, ErrSliceLength
	}
	return d.write(ctx, dep, span, data)
}

// readError sorts a failed body read: too slow, or not as long as its
// range.
func readError(err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrSliceTooSlow, err)
	}
	return fmt.Errorf("%w: %w", ErrSliceLength, err)
}

// recordTime is what a slice upload may take beyond the node's part, to
// record the node's answer.
const recordTime = 10 * time.Second

// write sends data, the slice span of dep's archive, to the node under the
// deploy's lock. The lock and what is recorded under it outlive the
// client: a node's answer counts whether or not the client waited for it.
// A deploy that must end is ended under that same lock, so no finish can
// start it in between. It is the only lock taken, so the order of locks
// holds.
func (d *Deploys) write(ctx context.Context, dep *models.StaticDeploy, span cpanel.ArchiveRange, data []byte) (int64, error) {
	nodeCtx, cancel := context.WithTimeout(ctx, d.nodeWriteTime)
	defer cancel()
	client, closeClient, err := d.dial(nodeCtx, dep)
	if err != nil {
		return 0, err
	}
	defer closeQuietly(ctx, closeClient)

	lockCtx, unlock := context.WithTimeout(context.WithoutCancel(ctx), d.nodeWriteTime+recordTime)
	defer unlock()
	var (
		received int64
		ended    string
	)
	end := func(cur *models.StaticDeploy, code string) {
		ended = code
		cur.State = models.StaticDeployFailed
		cur.ErrorCode = code
		cur.ErrorMessage = endMessages[code]
	}
	err = repo.NewStaticDeployRepo(d.db).WithUpload(lockCtx, dep.ID, func(cur *models.StaticDeploy) error {
		if err := uploadable(cur, d.now()); err != nil {
			return err
		}
		if cur.TotalBytes != 0 && cur.TotalBytes != span.Total {
			return ErrArchiveTotalMismatch
		}
		// Read without a lock: the site's row comes before this one in
		// the order of locks. Turning the site off ends its deploys under
		// its own lock; this catches what that does not, such as the
		// domain removed.
		removed, err := d.siteRemoved(nodeCtx, cur.DomainID)
		if err != nil {
			return err
		}
		if removed {
			end(cur, SiteRemovedCode)
			return nil
		}
		staged, found, err := d.staged(nodeCtx, client, cur)
		if err != nil {
			return nodeError(err)
		}
		if !found {
			end(cur, UploadLostCode)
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
		slot, err := d.send(nodeCtx, client, cur, span, data)
		if err != nil {
			if cur.StagingID != "" && status.Code(err) == codes.NotFound {
				end(cur, UploadLostCode)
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
	if ended != "" {
		return 0, &EndedError{Code: ended}
	}
	return received, nil
}

var endMessages = map[string]string{
	UploadLostCode:  "The server no longer holds the uploaded archive. Open a new deploy.",
	SiteRemovedCode: "The domain was removed or its static hosting was turned off.",

	NodeUnreachableCode:   "The version could not be made live within an hour. Deploy again.",
	NodeUnsupportedCode:   "The server does not support static sites.",
	VhostNotConfirmedCode: "The web server did not start serving the new version, so the site was put back as it was.",
	AccountSuspendedCode:  "The account was suspended.",
	LimitExceededCode:     "The archive is larger than the limit.",
	DeployRefusedCode:     "The server refused the version.",

	NodeUnavailableCode: "The server did not answer. Try again.",
	ReleaseMissingCode:  "The version no longer exists on the server.",
}

// siteRemoved reports whether the domain is gone or no longer has static
// hosting.
func (d *Deploys) siteRemoved(ctx context.Context, domainID uuid.UUID) (bool, error) {
	site, err := repo.NewStaticSiteRepo(d.db).Find(ctx, domainID)
	if err != nil {
		return false, err
	}
	if site == nil {
		return true, nil
	}
	domain, err := repo.NewDomainRepo(d.db).FindByID(ctx, domainID)
	if err != nil {
		return false, err
	}
	return domain == nil || domain.Status == models.DomainStatusDeleted, nil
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
// an archive past the limit, which no repeat changes, or another refusal,
// such as a node without space.
func nodeError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	case codes.Unimplemented:
		return fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	case codes.OutOfRange:
		return fmt.Errorf("%w: %w", ErrArchiveTooLarge, err)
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
// Finishing again with the same hash succeeds and changes nothing; the
// bool reports whether this call started the deploy. A site
// turned off or a domain removed ends the deploy with SiteRemovedCode.
func (d *Deploys) Finish(ctx context.Context, id uuid.UUID, sum []byte) (bool, error) {
	if len(sum) != sha256.Size {
		return false, ErrInvalidSHA256
	}
	dep, err := d.Get(ctx, id)
	if err != nil {
		return false, err
	}
	removed, finished := false, false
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
			_, err := deploys.Fail(ctx, id, SiteRemovedCode, endMessages[SiteRemovedCode])
			return err
		}
		if len(cur.ArchiveSHA256) != 0 && !bytes.Equal(cur.ArchiveSHA256, sum) {
			return ErrInvalidSHA256
		}
		if cur.TotalBytes == 0 || cur.ReceivedBytes < cur.TotalBytes {
			return ErrUploadIncomplete
		}
		finished = true
		return deploys.MarkFinished(ctx, id, sum)
	})
	if err != nil {
		return false, err
	}
	if removed {
		return false, &EndedError{Code: SiteRemovedCode}
	}
	if finished {
		d.Wake()
	}
	return finished, nil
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
	return nodeReports(ctx, db, account, models.StaticSitesCapability, now, staleAfter)
}

// nodeReports is nodeServesStaticSites for any capability.
func nodeReports(ctx context.Context, db *sql.DB, account *models.Account, capability string, now time.Time, staleAfter time.Duration) bool {
	if account.NodeID == nil {
		return false
	}
	health, err := repo.NewNodeHealthRepo(db).Get(ctx, *account.NodeID)
	if err != nil || health.IsStale(now, staleAfter) {
		return false
	}
	return health.HasCapability(capability)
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
