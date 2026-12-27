package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	defaultRunnerTick   = 5 * time.Second
	defaultLeaseRefresh = time.Minute
	// deployTime bounds one Deploy, which unpacks the whole archive.
	deployTime = 15 * time.Minute
	// activateTime bounds one Activate, which checks the version's settings.
	activateTime = time.Minute
	// maxRunningDeploys is how many sites one panel process deploys at a
	// time.
	maxRunningDeploys = 4
	// releaseTime bounds giving a deploy back, also while shutting down.
	releaseTime = 5 * time.Second
	// defaultClearTime bounds removing a version nobody wants any more. It
	// fits the panel's shutdown.
	defaultClearTime = 20 * time.Second

	// The node's text is stored and shown to the customer.
	maxErrorMessageBytes = 1000
	maxErrorCodeBytes    = 64
	maxNotices           = 100
	maxNoticeBytes       = 500
	maxIncompletePaths   = 20
	maxPathBytes         = 4 << 10
)

// retryDelays are the waits after each attempt the node did not answer;
// the last one repeats until repo.StaticDeployRetryTime ends.
var retryDelays = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

// errLeaseLost stops the work on a deploy that another runner took over or
// that ended, as when its site was turned off.
var errLeaseLost = errors.New("the deploy is no longer held by this runner")

// RunnerConfig configures a Runner; the zero durations are the defaults.
type RunnerConfig struct {
	// Claimant names this runner in the leases. No two panel processes
	// share one.
	Claimant string
	// Tick is how often the runner looks for work without being woken.
	Tick time.Duration
	// LeaseRefresh is how often a running deploy renews its lease.
	LeaseRefresh time.Duration
	Logger       *slog.Logger
}

// Runner applies finished deploys: it has the node make each version live,
// switches the site's roots for the first one, and records the outcome.
//
// Any number of panels may run one. A deploy is worked on under a lease,
// and everything written to it or to its site on its behalf is in a
// transaction that checks the lease, so a runner that lost it changes
// nothing. Each step can be repeated: a deploy left behind at any point is
// claimed again and started from the beginning.
type Runner struct {
	svc  *Service
	cfg  RunnerConfig
	log  *slog.Logger
	wake chan struct{}
}

// NewRunner builds a runner on svc, whose dialer and events it uses.
func NewRunner(svc *Service, cfg RunnerConfig) *Runner {
	if cfg.Tick <= 0 {
		cfg.Tick = defaultRunnerTick
	}
	if cfg.LeaseRefresh <= 0 {
		cfg.LeaseRefresh = defaultLeaseRefresh
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Runner{svc: svc, cfg: cfg, log: cfg.Logger, wake: make(chan struct{}, 1)}
}

// Wake makes the runner look for work now. It never blocks.
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Start applies deploys until ctx ends, then waits until those it was
// working on are given back.
func (r *Runner) Start(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.Tick)
	defer ticker.Stop()
	places := make(chan struct{}, maxRunningDeploys)
	finishing, removing, confirming := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	var running sync.WaitGroup
	defer running.Wait()
	for {
		r.beside(ctx, finishing, &running, "finish abandoned switches", r.svc.FinishAbandoned)
		r.beside(ctx, removing, &running, "delete the folders of removed domains", r.svc.RemoveFolders)
		r.beside(ctx, confirming, &running, "confirm the choices of earlier versions", func(ctx context.Context) error {
			return r.confirmRevisions(ctx, &running)
		})
		r.look(ctx, places, &running)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

// beside runs pass, work no deploy does, beside the deploys unless its last
// run still holds place: each may wait for its node.
func (r *Runner) beside(ctx context.Context, place chan struct{}, running *sync.WaitGroup, what string, pass func(context.Context) error) {
	select {
	case place <- struct{}{}:
	default:
		return
	}
	running.Go(func() {
		defer func() { <-place }()
		defer func() {
			if p := recover(); p != nil {
				r.log.ErrorContext(ctx, "static deploy runner: "+what+" panicked", "panic", p)
			}
		}()
		if err := pass(ctx); err != nil {
			r.warn(ctx, what, err)
		}
	})
}

// look ends the uploads whose time passed and starts every deploy that is
// ready while there is a place.
func (r *Runner) look(ctx context.Context, places chan struct{}, running *sync.WaitGroup) {
	deploys := repo.NewStaticDeployRepo(r.svc.db)
	if _, err := deploys.Expire(ctx, r.svc.now()); err != nil {
		r.warn(ctx, "expire unfinished deploys", err)
	}
	for ctx.Err() == nil {
		select {
		case places <- struct{}{}:
		default:
			return // the end of a running one wakes the runner
		}
		work := r.endOverdue
		dep, err := deploys.ClaimOverdue(ctx, r.cfg.Claimant)
		if err == nil && dep == nil {
			work = r.apply
			dep, err = deploys.ClaimNext(ctx, r.cfg.Claimant)
		}
		if err != nil || dep == nil {
			<-places
			if err != nil {
				r.warn(ctx, "claim a deploy", err)
			}
			return
		}
		running.Go(func() {
			defer func() {
				<-places
				r.Wake()
			}()
			r.run(ctx, dep, work)
		})
	}
}

func (r *Runner) warn(ctx context.Context, what string, err error) {
	if ctx.Err() == nil {
		r.log.WarnContext(ctx, "static deploy runner: "+what, "error", err)
	}
}

// run works on one claimed deploy under its lease and gives it back. An
// error of work means the deploy is still applying: it is tried again
// later, or at once by the next panel when this one is stopping.
func (r *Runner) run(ctx context.Context, dep *models.StaticDeploy, work func(context.Context, *models.StaticDeploy) error) {
	log := r.log.With("deploy_id", dep.ID, "domain_id", dep.DomainID)
	workCtx, cancel := context.WithCancelCause(ctx)
	stop := r.keepLease(workCtx, dep.ID, cancel)
	err := r.guarded(workCtx, dep, work)
	lost := errors.Is(err, repo.ErrStaticDeployLeaseLost) || errors.Is(context.Cause(workCtx), errLeaseLost)
	cancel(nil)
	stop()

	doneCtx, done := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer done()
	deploys := repo.NewStaticDeployRepo(r.svc.db)
	if err != nil && !lost && ctx.Err() == nil {
		log.WarnContext(ctx, "static deploy not applied, trying again", "attempt", dep.Attempts+1, "error", err)
		delay := retryDelays[min(dep.Attempts, len(retryDelays)-1)]
		if err := deploys.Retry(doneCtx, dep.ID, r.cfg.Claimant, delay, cleanText(err.Error(), maxErrorMessageBytes)); err == nil {
			return
		} else if !errors.Is(err, repo.ErrStaticDeployLeaseLost) {
			// Giving it back without the wait would start it again at
			// once; its lease passes by itself.
			log.ErrorContext(ctx, "static deploy: store the next attempt", "error", err)
			return
		}
	}
	if err := deploys.ReleaseLease(doneCtx, dep.ID, r.cfg.Claimant); err != nil {
		log.ErrorContext(ctx, "static deploy: release the lease", "error", err)
	}
}

// guarded makes a panic one failed attempt: the rest of the panel and the
// other deploys go on.
func (r *Runner) guarded(ctx context.Context, dep *models.StaticDeploy, work func(context.Context, *models.StaticDeploy) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return work(ctx, dep)
}

// keepLease renews the lease until the returned function is called. It
// cancels the work with errLeaseLost once the deploy is no longer held, or
// may no longer be because the database did not answer for too long.
func (r *Runner) keepLease(ctx context.Context, id uuid.UUID, cancel context.CancelCauseFunc) func() {
	ctx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(r.cfg.LeaseRefresh)
		defer ticker.Stop()
		held := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			asked := time.Now()
			refreshCtx, done := context.WithTimeout(ctx, r.cfg.LeaseRefresh)
			err := repo.NewStaticDeployRepo(r.svc.db).RefreshLease(refreshCtx, id, r.cfg.Claimant)
			done()
			switch {
			case err == nil:
				held = asked
			case ctx.Err() != nil:
				return
			case errors.Is(err, repo.ErrStaticDeployLeaseLost),
				time.Since(held)+r.cfg.LeaseRefresh >= repo.StaticDeployLease:
				cancel(errLeaseLost)
				return
			default:
				r.log.WarnContext(ctx, "static deploy: refresh the lease", "deploy_id", id, "error", err)
			}
		}
	}()
	return func() {
		stop()
		<-stopped
	}
}

// apply has the node make dep's version live and records it. It returns
// nil once the deploy ended, whatever the outcome.
func (r *Runner) apply(ctx context.Context, dep *models.StaticDeploy) error {
	domain, account, err := r.load(ctx, dep)
	if errors.Is(err, ErrStaticSiteOff) || errors.Is(err, ErrDomainGone) {
		return r.fail(ctx, dep, SiteRemovedCode)
	}
	if err != nil {
		return err
	}
	// The limits in force now, not those of the upload: the operator may
	// have lowered them since.
	limits, err := LoadLimits(ctx, repo.NewSystemSettingsRepo(r.svc.db))
	if err != nil {
		return err
	}
	if dep.TotalBytes > limits.ArchiveBytes && dep.Attempts == 0 {
		// The node may have the version, perhaps live, from a call whose
		// answer was lost. After a failed attempt that is assumed; a panel
		// that stopped during the first one counted none, so ask.
		made, err := r.svc.listReleases(ctx, nodeOf(account), account.ID.String(), domain.Name)
		if err != nil {
			return fmt.Errorf("ask whether the node has the version: %w", err)
		}
		if _, present := releaseIDs(made); !slices.Contains(present, dep.ID) {
			return r.fail(ctx, dep, LimitExceededCode)
		}
	}
	if err = r.makeLive(ctx, dep, domain, account, limits); err != nil {
		if cerr := r.clearTurnedOff(ctx, dep); cerr != nil {
			r.log.WarnContext(ctx, "static deploy: the node keeps a version of a site that was turned off",
				"deploy_id", dep.ID, "domain", domain.Name, "error", cerr)
		}
	}
	return err
}

// makeLive is apply from the first call to the node on.
func (r *Runner) makeLive(ctx context.Context, dep *models.StaticDeploy, domain *models.Domain, account *models.Account, limits Limits) error {
	if err := r.svc.sendRevisions(ctx, account, revisionsPushTime); err != nil {
		return err
	}
	resp, err := r.deploy(ctx, dep, domain, account, limits)
	if status.Code(err) == codes.Unimplemented {
		return r.fail(ctx, dep, NodeUnsupportedCode)
	}
	if err != nil {
		return err
	}
	if refused := resp.GetError(); refused != nil {
		return r.failWith(ctx, dep, refusal(refused))
	}
	if resp.GetRelease().GetId() != dep.ID.String() {
		return fmt.Errorf("the node answered with version %q", resp.GetRelease().GetId())
	}
	present, refused, err := r.ensureLive(ctx, dep, domain, account)
	if err != nil {
		return err
	}
	if refused != nil {
		return r.failWith(ctx, dep, refusal(refused))
	}

	var ended *models.StaticDeploy
	err = r.svc.publish(ctx, dep.DomainID, dep.ID, publishSteps{
		// A panel that stopped during the push may not have told of every
		// domain, and counted no attempt.
		told: dep.Attempts > 0,
		switching: func(ctx context.Context, tx *sql.Tx) error {
			return repo.NewStaticDeployRepo(tx).RefreshLease(ctx, dep.ID, r.cfg.Claimant)
		},
		confirmed: func(ctx context.Context, tx *sql.Tx) error {
			deploys := repo.NewStaticDeployRepo(tx)
			if err := deploys.MarkActive(ctx, dep.ID, r.cfg.Claimant, result(resp)); err != nil {
				return err
			}
			if present != nil { // else the next Sync sets the others right
				if err := deploys.SyncReleases(ctx, dep.DomainID, &dep.ID, present); err != nil {
					return err
				}
			}
			var err error
			ended, err = deploys.FindByID(ctx, dep.ID)
			return err
		},
	})
	switch {
	case err == nil:
		r.svc.emitDeployEnd(ctx, ended)
		return nil
	case errors.Is(err, ErrStaticSiteOff), errors.Is(err, ErrDomainGone):
		return r.fail(ctx, dep, SiteRemovedCode)
	case errors.Is(err, ErrVhostNotConfirmed):
		return r.notConfirmed(ctx, dep)
	}
	return err
}

// load reads what a deploy of dep needs, and whether its site is still
// there.
func (r *Runner) load(ctx context.Context, dep *models.StaticDeploy) (*models.Domain, *models.Account, error) {
	domain, err := repo.NewDomainRepo(r.svc.db).FindByID(ctx, dep.DomainID)
	if err != nil {
		return nil, nil, err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return nil, nil, ErrDomainGone
	}
	on, err := r.svc.IsOn(ctx, dep.DomainID)
	if err != nil {
		return nil, nil, err
	}
	if !on {
		return nil, nil, ErrStaticSiteOff
	}
	account, err := loadAccount(ctx, r.svc.db, domain)
	if err != nil {
		return nil, nil, err
	}
	return domain, account, nil
}

func (r *Runner) deploy(ctx context.Context, dep *models.StaticDeploy, domain *models.Domain, account *models.Account, limits Limits) (*agentv1.DeploySiteResponse, error) {
	var resp *agentv1.DeploySiteResponse
	err := r.svc.onNode(ctx, nodeOf(account), deployTime, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		if err := r.stillWanted(ctx, dep); err != nil {
			return err
		}
		resp, err = client.Deploy(ctx, &agentv1.DeploySiteRequest{
			TenantId:          account.ID.String(),
			Domain:            domain.Name,
			ReleaseId:         dep.ID.String(),
			StagingId:         dep.StagingID,
			Sha256:            dep.ArchiveSHA256,
			MaxExtractedBytes: uint64(limits.ExtractedBytes), // #nosec G115 -- LoadLimits gives 1 to MaxExtractedBytes
			MaxEntries:        uint32(limits.Entries),        // #nosec G115 -- LoadLimits gives 1 to MaxEntries
		})
		return err
	})
	return resp, err
}

// ensureLive returns the versions the node holds after Deploy, nil when it
// does not say. The node answers a repeated Deploy as it did the first
// time, also when another version was made live in between. Unless the node
// lists dep's version as live it is therefore activated, which changes
// nothing when it is live already; the node may refuse that.
func (r *Runner) ensureLive(ctx context.Context, dep *models.StaticDeploy, domain *models.Domain, account *models.Account) ([]uuid.UUID, *agentv1.SiteError, error) {
	node, tenant := nodeOf(account), account.ID.String()
	onNode, err := r.svc.listReleases(ctx, node, tenant, domain.Name)
	if err != nil {
		r.warn(ctx, "list the versions after a deploy", err)
	}
	live, present := releaseIDs(onNode)
	if !slices.Contains(present, dep.ID) {
		present = nil // a list without the version just made says nothing
	} else if live != nil && *live == dep.ID {
		return present, nil, nil
	}
	// This replaces another version, and the choice may be a new one since
	// the Deploy.
	if err := r.svc.sendRevisions(ctx, account, revisionsPushTime); err != nil {
		return nil, nil, err
	}
	var resp *agentv1.ActivateSiteResponse
	err = r.svc.onNode(ctx, node, activateTime, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		if err := r.stillWanted(ctx, dep); err != nil {
			return err
		}
		resp, err = client.Activate(ctx, &agentv1.ActivateSiteRequest{TenantId: tenant, Domain: domain.Name, ReleaseId: dep.ID.String()})
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("activate the version: %w", err)
	}
	if refused := resp.GetError(); refused != nil {
		return nil, refused, nil
	}
	if resp.GetRelease().GetId() != dep.ID.String() || !resp.GetRelease().GetLive() {
		return nil, nil, fmt.Errorf("the node answered the activation with version %q, live %t",
			resp.GetRelease().GetId(), resp.GetRelease().GetLive())
	}
	return present, nil, nil
}

// stillWanted is asked right before a call that makes a version live. The
// node does not know that a site was turned off; that ends the deploy in
// the same transaction, and with it this runner's lease.
func (r *Runner) stillWanted(ctx context.Context, dep *models.StaticDeploy) error {
	return repo.NewStaticDeployRepo(r.svc.db).RefreshLease(ctx, dep.ID, r.cfg.Claimant)
}

// clearTurnedOff removes dep's version from the node when its site was
// turned off while the node was asked to make it live: the call may have
// reached the node after the removal of the site's versions. A site that
// is on, also again, keeps it, and the node itself drops the version of a
// removed domain.
func (r *Runner) clearTurnedOff(ctx context.Context, dep *models.StaticDeploy) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.svc.clearTime)
	defer cancel()
	ticker := time.NewTicker(r.svc.confirmPoll)
	defer ticker.Stop()
	for {
		err := r.clearVersion(ctx, dep)
		if err == nil || errors.Is(err, errSiteOnAgain) {
			return nil
		}
		// The site may be busy, or served until the pushes of the turning
		// off are through, or the database away.
		select {
		case <-ctx.Done():
			return err
		case <-ticker.C:
		}
	}
}

func (r *Runner) clearVersion(ctx context.Context, dep *models.StaticDeploy) error {
	on, err := r.svc.IsOn(ctx, dep.DomainID)
	if err != nil || on {
		return err
	}
	domain, err := repo.NewDomainRepo(r.svc.db).FindByID(ctx, dep.DomainID)
	if err != nil || domain == nil || domain.Status == models.DomainStatusDeleted {
		return err
	}
	account, err := loadAccount(ctx, r.svc.db, domain)
	if err != nil {
		return err
	}
	node, tenant := nodeOf(account), account.ID.String()
	// The node answers once it no longer works on the version, also when
	// the runner gave up the call that makes it live.
	var refused *agentv1.SiteError
	if err := r.svc.onNode(ctx, node, r.svc.clearTime, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		resp, err := client.DeleteRelease(ctx, &agentv1.DeleteSiteReleaseRequest{
			TenantId: tenant, Domain: domain.Name, ReleaseId: dep.ID.String(),
		})
		refused = resp.GetError()
		return err
	}); status.Code(err) == codes.FailedPrecondition {
		// The domain follows another site by now: not for this call to
		// clear, however often it is asked.
		return nil
	} else if err != nil || refused == nil {
		return err
	}
	// The version the node's link names goes only with the whole site, so
	// it stays when the customer kept others.
	onNode, err := r.svc.listReleases(ctx, node, tenant, domain.Name)
	if err != nil {
		return err
	}
	for _, release := range onNode {
		if release.GetId() != dep.ID.String() {
			return nil
		}
	}
	return r.svc.removeSite(ctx, account, domain)
}

// notConfirmed ends a first version the node did not serve in time. The
// node serves a suspended account's sites as suspended, so then it says
// nothing about the version, which waits for the account instead.
func (r *Runner) notConfirmed(ctx context.Context, dep *models.StaticDeploy) error {
	account, err := repo.NewAccountRepo(r.svc.db).FindByID(ctx, dep.AccountID)
	if err != nil {
		return fmt.Errorf("load account of deploy %s: %w", dep.ID, err)
	}
	if account == nil || account.Status == models.StatusDeleted {
		return r.fail(ctx, dep, SiteRemovedCode)
	}
	if account.EffectiveStatus() != models.StatusActive {
		return ErrAccountSuspended
	}
	return r.fail(ctx, dep, VhostNotConfirmedCode)
}

// endOverdue ends a deploy that could not be applied within
// repo.StaticDeployRetryTime, with what stood in its way. The node may have
// made the version live all the same, when only its answers were lost: it is
// asked once more, so that the deploy ends as what the visitors see.
func (r *Runner) endOverdue(ctx context.Context, dep *models.StaticDeploy) error {
	domain, account, err := r.load(ctx, dep)
	switch {
	case errors.Is(err, ErrStaticSiteOff), errors.Is(err, ErrDomainGone), errors.Is(err, sql.ErrNoRows):
		return r.fail(ctx, dep, SiteRemovedCode)
	case err != nil:
		return err
	case account.Status == models.StatusDeleted:
		return r.fail(ctx, dep, SiteRemovedCode)
	case account.EffectiveStatus() != models.StatusActive:
		return r.endLate(ctx, dep, domain, AccountSuspendedCode)
	}
	return r.endLate(ctx, dep, domain, NodeUnreachableCode)
}

func (r *Runner) endLate(ctx context.Context, dep *models.StaticDeploy, domain *models.Domain, code string) error {
	ended, err := r.end(ctx, dep, repo.StaticDeployFailure{Code: code, Message: endMessages[code]})
	if err != nil {
		return err
	}
	log := r.log.With("deploy_id", dep.ID, "domain", domain.Name)
	// Detached: the lease of a deploy that ended cannot be renewed, which
	// cancels ctx.
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer cancel()
	if _, err := r.svc.Sync(syncCtx, domain); err != nil {
		log.WarnContext(ctx, "static deploy: read the versions after an overdue end", "error", err)
	}
	// Sync may have recorded the version before it failed. Only a version
	// that was live leaves failed, also when the site was turned off since.
	readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer cancelRead()
	stored, err := repo.NewStaticDeployRepo(r.svc.db).FindByID(readCtx, dep.ID)
	if err != nil {
		log.WarnContext(ctx, "static deploy: read an overdue deploy again", "error", err)
	}
	if stored != nil && stored.State != models.StaticDeployFailed {
		ended = stored
		ended.State = models.StaticDeployActive
	} else {
		log.ErrorContext(ctx, "static deploy: not live within its time", "code", code,
			"attempts", dep.Attempts, "last_error", dep.LastError)
	}
	r.svc.emitDeployEnd(ctx, ended)
	return nil
}

func (r *Runner) fail(ctx context.Context, dep *models.StaticDeploy, code string) error {
	return r.failWith(ctx, dep, repo.StaticDeployFailure{Code: code, Message: endMessages[code]})
}

func (r *Runner) failWith(ctx context.Context, dep *models.StaticDeploy, why repo.StaticDeployFailure) error {
	ended, err := r.end(ctx, dep, why)
	if err == nil {
		r.svc.emitDeployEnd(ctx, ended)
	}
	return err
}

// end ends dep as failed and, in the same transaction, takes back a switch
// of its site that the node has not confirmed. It returns the deploy as
// stored then: the customer's next change does not alter what is reported.
func (r *Runner) end(ctx context.Context, dep *models.StaticDeploy, why repo.StaticDeployFailure) (*models.StaticDeploy, error) {
	var back *takenBack
	var ended *models.StaticDeploy
	if err := r.svc.inTx(ctx, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, dep.DomainID)
		if err != nil {
			return err
		}
		if back, err = takeBack(ctx, tx, site, dep.ID); err != nil {
			return err
		}
		deploys := repo.NewStaticDeployRepo(tx)
		if err := deploys.FailApplying(ctx, dep.ID, r.cfg.Claimant, why); err != nil {
			return err
		}
		ended, err = deploys.FindByID(ctx, dep.ID)
		return err
	}); err != nil {
		return nil, err
	}
	r.svc.pushTakenBack(ctx, back)
	return ended, nil
}

func refusal(e *agentv1.SiteError) repo.StaticDeployFailure {
	why := repo.StaticDeployFailure{
		Code:    cleanText(e.GetCode(), maxErrorCodeBytes),
		Message: cleanText(e.GetMessage(), maxErrorMessageBytes),
		Line:    clampInt32(e.GetLine()),
	}
	if why.Code == "" {
		why.Code = DeployRefusedCode
	}
	if why.Message == "" {
		why.Message = endMessages[DeployRefusedCode]
	}
	return why
}

func result(resp *agentv1.DeploySiteResponse) repo.StaticDeployResult {
	return repo.StaticDeployResult{
		Files:   clampInt32(resp.GetRelease().GetFiles()),
		Bytes:   clampInt64(resp.GetRelease().GetBytes()),
		Skipped: clampInt32(resp.GetSkipped()),
		Notices: cleanNotices(resp.GetNotices()),
	}
}

func cleanNotices(notices []string) []string {
	out := []string{}
	for _, notice := range notices[:min(len(notices), maxNotices)] {
		out = append(out, cleanText(notice, maxNoticeBytes))
	}
	return out
}

// cleanPaths makes the paths a version lacks storable and showable. File names
// are the customer's and may hold any bytes.
func cleanPaths(paths []string) []string {
	out := []string{}
	for _, p := range paths[:min(len(paths), maxIncompletePaths)] {
		out = append(out, cleanText(p, maxPathBytes))
	}
	return out
}

// clampInt32 fits a count of the node into a PostgreSQL INTEGER.
func clampInt32(n uint32) int { return int(min(n, math.MaxInt32)) }

// clampInt64 fits a size of the node into a PostgreSQL BIGINT.
func clampInt64(n uint64) int64 { return int64(min(n, math.MaxInt64)) } // #nosec G115 -- bounded by min

// cleanText makes text of the node storable: valid UTF-8 without NUL,
// which PostgreSQL refuses, and at most limit bytes.
func cleanText(s string, limit int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "?")
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "")
	}
	return s
}
