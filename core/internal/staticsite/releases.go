package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// defaultAnswerTime, defaultLookTime for the versions as they are then
	// and noteTime fit the 60 seconds a request has.
	defaultAnswerTime = 50 * time.Second
	defaultLookTime   = 7 * time.Second
	noteTime          = time.Second
	// deleteTime and recordTime bound DeleteRelease after its checks, for
	// the same reason.
	deleteTime = 45 * time.Second
	// removalTime is how long the removal of a site's last version holds the
	// site. It outlasts every call made meanwhile, so one whose answer was
	// lost is no longer on its way when the next deploy starts.
	removalTime = time.Minute
	// defaultSwitchTime leaves a site that is already served time for the
	// rest of the activation before the answer.
	defaultSwitchTime = 40 * time.Second
	// activationTime is how long an activation holds its site until the
	// node switched. It outlasts defaultSwitchTime and the question after a
	// lost answer. A first version then gets abandonedSwitchTime.
	activationTime = 90 * time.Second
)

var (
	// ErrDeployRunning: a deploy of the site is being applied.
	ErrDeployRunning = errors.New("a deploy of the site is being applied")
	// ErrActivationRunning: a version of the site is being made live.
	ErrActivationRunning = errors.New("a version of the site is being made live")
	// ErrReleaseMissing: the node does not have the version.
	ErrReleaseMissing = errors.New("the version does not exist")
	// ErrReleaseLive: the node serves the version, so it is not deleted.
	ErrReleaseLive = errors.New("the version is live")
	// ErrReleaseLinked: no version of the site is live, but the node's link
	// still names this one among others, and the node deletes no such
	// version.
	ErrReleaseLinked = errors.New("the server's link names the version")
)

// RefusedError is the node's refusal of a version. Why is for the customer
// whose version it is: its message can quote their settings file, so the
// error's own text leaves it out.
type RefusedError struct{ Why DeployError }

func (e *RefusedError) Error() string { return "the node refused the version: " + e.Why.Code }

// States of an Activation.
const (
	ActivationRunning = "running"
	ActivationFailed  = "failed"
)

// Activation is how making a version live stands.
type Activation struct {
	State string `json:"state"`
	// Error is why it failed.
	Error *DeployError `json:"error,omitempty"`
}

// Activated is the version that is live after an Activate, or the one still
// being made live.
type Activated struct {
	Release
	Notices []string `json:"notices"`
	// Running is set when the site is not served yet. The list of versions
	// tells the outcome.
	Running bool `json:"-"`
}

// Releases lists the versions of d, newest first, as the node has them, and
// makes the panel follow them (see Sync). The version that is being made
// live says so, and so does one that could not become the site's first.
func (s *Service) Releases(ctx context.Context, d *models.Domain) ([]Release, error) {
	if !eligible(d) {
		return nil, ErrNotEligible
	}
	// Read before the versions: an activation that ends in between is shown
	// as running once more, and never as gone without its outcome.
	activation, err := repo.NewStaticActivationRepo(s.db).Find(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	releases, err := s.Sync(ctx, d)
	if status.Code(err) == codes.Unimplemented {
		return nil, fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	}
	if err != nil || activation == nil {
		return releases, err
	}
	live := liveOf(releases)
	for i := range releases {
		r := &releases[i]
		switch {
		case r.ID != activation.Release.String():
		case activation.Running && !activation.Removing && !r.Live:
			r.Activation = &Activation{State: ActivationRunning}
		case !activation.Running && live == nil:
			r.Activation = &Activation{State: ActivationFailed, Error: &DeployError{
				Code: activation.ErrorCode, Message: activation.ErrorMessage, Line: activation.ErrorLine,
			}}
		}
	}
	return releases, nil
}

func liveOf(releases []Release) *Release {
	for i := range releases {
		if releases[i].Live {
			return &releases[i]
		}
	}
	return nil
}

// Activate makes release, a version the node has, the live one of d. For a
// site that serves no version yet it also switches the roots, as a first
// deploy does (see Publish), which can take minutes: past answerTime the
// answer is the version with Running set, and the list of versions tells the
// outcome. The work does not depend on ctx, so a caller that goes away
// leaves nothing half done, and a Runner finishes what a panel that stopped
// left. A version that lacks files is refused with RevisionIncompleteCode
// unless acceptIncomplete is set. accepted, if not nil, runs once the work is
// certain to start, before the node is asked. The answer is the version the
// node serves in the end, which is another one when somebody else changed it
// meanwhile.
func (s *Service) Activate(ctx context.Context, d *models.Domain, release uuid.UUID, acceptIncomplete bool, accepted func()) (*Activated, error) {
	return s.ActivateWithToken(ctx, d, release, nil, acceptIncomplete, accepted)
}

// ActivateWithToken checks the API token again under the same site lock as transfer.
func (s *Service) ActivateWithToken(ctx context.Context, d *models.Domain, release uuid.UUID, token *uuid.UUID, acceptIncomplete bool, accepted func()) (*Activated, error) {
	if !eligible(d) {
		return nil, ErrNotEligible
	}
	workCtx, end, err := s.work.start(ctx)
	if err != nil {
		return nil, err
	}
	holder := uuid.New()
	if err := s.claimActivation(ctx, d, release, holder, token); err != nil {
		end()
		return nil, err
	}
	if accepted != nil {
		accepted()
	}
	type outcome struct {
		out *Activated
		err error
	}
	done, switched := make(chan outcome, 1), make(chan switchedRelease, 1)
	var answered atomic.Bool
	go func() {
		defer end()
		out, err := s.activate(workCtx, d, release, holder, acceptIncomplete, switched)
		done <- outcome{out, err}
		logActivation(workCtx, d, release, err, answered.Load())
	}()
	timer := time.NewTimer(s.answerTime)
	defer timer.Stop()
	select {
	case o := <-done:
		return o.out, o.err
	case <-timer.C:
	}
	answered.Store(true)
	select {
	case o := <-done: // it ended right now, perhaps without a log
		return o.out, o.err
	default:
		return s.stillActivating(ctx, d, release, switched), nil
	}
}

// logActivation tells the operator how an activation ended that nobody may
// be told of: one whose request was answered before, and any error that is
// the panel's own. A refusal's text is the customer's and stays out.
func logActivation(ctx context.Context, d *models.Domain, release uuid.UUID, err error, answered bool) {
	log := slog.With("domain", d.Name, "release", release)
	why, known := activationFailure(err)
	switch {
	case err != nil && ctx.Err() != nil:
		log.InfoContext(ctx, "static site: an activation is left to the next panel", "error", err)
	case err != nil && !known:
		log.ErrorContext(ctx, "static site: activation failed", "error", err)
	case err != nil && answered:
		log.WarnContext(ctx, "static site: activation ended after its answer", "code", why.Code, "error", err)
	case answered:
		log.InfoContext(ctx, "static site: activation ended after its answer")
	}
}

// stillActivating describes release while its activation goes on.
func (s *Service) stillActivating(ctx context.Context, d *models.Domain, release uuid.UUID, switched <-chan switchedRelease) *Activated {
	on := switchedRelease{notices: []string{}}
	select {
	case on = <-switched:
	default:
	}
	out := &Activated{Notices: on.notices, Running: true}
	lookCtx, cancel := context.WithTimeout(ctx, s.lookTime)
	defer cancel()
	releases, err := s.Releases(lookCtx, d)
	if err != nil {
		slog.WarnContext(ctx, "static site: read the versions during an activation", "domain", d.Name, "error", err)
	}
	for _, r := range releases {
		if r.ID == release.String() {
			out.Release = r
		}
	}
	switch {
	case out.Live:
		out.Running = false // it ended right now
		return out
	case out.ID == "":
		out.Release = s.describe(ctx, d, release, on.release, false)
	}
	if out.Activation == nil {
		out.Activation = &Activation{State: ActivationRunning}
	}
	return out
}

// describe is release as the node named it when it switched, or with no more
// than its id when the node did not.
func (s *Service) describe(ctx context.Context, d *models.Domain, release uuid.UUID, on *agentv1.SiteRelease, live bool) Release {
	ctx, cancel := context.WithTimeout(ctx, noteTime)
	defer cancel()
	note := ""
	if dep, err := repo.NewStaticDeployRepo(s.db).FindByID(ctx, release); err != nil {
		slog.WarnContext(ctx, "static site: read the note of a version", "domain", d.Name, "error", err)
	} else if dep != nil && dep.DomainID == d.ID {
		note = dep.Note
	}
	out := newRelease(on, note, live)
	out.ID = release.String()
	return out
}

// claimActivation reserves the site of d for making release live. The row of
// the site is locked, as it is for a finish: a deploy that is applying is
// seen here, and one finished later finds the reservation and waits.
func (s *Service) claimActivation(ctx context.Context, d *models.Domain, release, holder uuid.UUID, token *uuid.UUID) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockChangeable(ctx, tx, d); err != nil {
			return err
		}
		if token != nil {
			var user uuid.UUID
			if err := tx.QueryRowContext(ctx, "SELECT user_id FROM accounts WHERE id=$1", d.AccountID).Scan(&user); err != nil {
				return err
			}
			if err := lockDeployToken(ctx, tx, token, user); err != nil {
				return err
			}
		}
		busy, err := repo.NewStaticDeployRepo(tx).SiteBusy(ctx, d.ID)
		if err != nil {
			return err
		}
		if busy {
			return ErrDeployRunning
		}
		return repo.NewStaticActivationRepo(tx).Start(ctx, d.ID, release, holder, activationTime)
	})
	if errors.Is(err, repo.ErrStaticActivationRunning) {
		return ErrActivationRunning
	}
	return err
}

// lockChangeable locks the site of d, whose versions the customer wants to
// change, and returns it: the site is on, the domain is there and the
// account is active.
func lockChangeable(ctx context.Context, tx *sql.Tx, d *models.Domain) (*models.StaticSite, error) {
	site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	domain, err := repo.NewDomainRepo(tx).FindByID(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return nil, ErrDomainGone
	}
	account, err := repo.NewAccountRepo(tx).FindByID(ctx, domain.AccountID)
	switch {
	case err != nil:
		return nil, fmt.Errorf("load account of %s: %w", d.Name, err)
	case account == nil || account.Status == models.StatusDeleted:
		return nil, ErrDomainGone
	case account.EffectiveStatus() != models.StatusActive:
		return nil, ErrAccountSuspended
	case site == nil:
		return nil, ErrStaticSiteOff
	}
	return site, nil
}

// switchedRelease is a version the node's link leads to. release is nil when
// only the link is known.
type switchedRelease struct {
	release *agentv1.SiteRelease
	notices []string
}

// activate carries out an activation that holder holds, ends it and
// describes what is live. When ctx ends, it is given back to the next panel.
func (s *Service) activate(ctx context.Context, d *models.Domain, release, holder uuid.UUID, acceptIncomplete bool, switched chan<- switchedRelease) (out *Activated, err error) {
	defer recovered(ctx, d, &err)
	on, err := s.makeLive(ctx, d, release, holder, acceptIncomplete, switched)
	if err != nil && ctx.Err() != nil {
		s.releaseSite(ctx, d, func(ctx context.Context, activations *repo.StaticActivationRepo) error {
			return activations.GiveBack(ctx, d.ID, holder)
		})
		return nil, err
	}
	// A removed domain takes its site with it, so off may mean either.
	if errors.Is(err, repo.ErrStaticActivationLost) || errors.Is(err, ErrStaticSiteOff) {
		err = s.whyLost(ctx, d)
	}
	why, known := activationFailure(err)
	if err != nil {
		s.endActivation(ctx, d, holder, why)
	}
	// After an error of the panel itself the node may serve the version all
	// the same, and the panel has to follow it.
	if err != nil && !errors.Is(err, ErrSuperseded) && (known || on == nil) {
		return nil, err
	}
	releases, serr := s.Releases(ctx, d)
	if serr != nil {
		slog.WarnContext(ctx, "static site: read the versions after an activation", "domain", d.Name, "error", serr)
	}
	live := liveOf(releases)
	switch {
	case live != nil && (err == nil || errors.Is(err, ErrSuperseded) || live.ID == release.String()):
		out = &Activated{Release: *live, Notices: []string{}}
		if on != nil && live.ID == release.String() {
			out.Notices = on.notices
		}
		return out, nil
	case err != nil:
		return nil, err
	case serr == nil:
		// It was live when this ended, and no version is now.
		return nil, s.whyLost(ctx, d)
	}
	return &Activated{Release: s.describe(ctx, d, release, on.release, true), Notices: on.notices}, nil
}

// recovered turns a panic of the work on d into its error. The stack is only
// in the log.
func recovered(ctx context.Context, d *models.Domain, err *error) {
	if p := recover(); p != nil {
		slog.ErrorContext(ctx, "static site: panic while making a version live",
			"domain", d.Name, "panic", p, "stack", string(debug.Stack()))
		*err = fmt.Errorf("make a version of %s live: panic: %v", d.Name, p)
	}
}

// makeLive has the node switch to release and records it, with the roots for
// a site's first version. It returns what the node switched to, also with an
// error of what came after.
func (s *Service) makeLive(ctx context.Context, d *models.Domain, release, holder uuid.UUID, acceptIncomplete bool, switched chan<- switchedRelease) (on *switchedRelease, err error) {
	defer recovered(ctx, d, &err)
	on, err = s.switchOnNode(ctx, d, release, holder, acceptIncomplete)
	if err == nil {
		switched <- *on
		err = s.publish(ctx, d.ID, release, publishSteps{
			switching: func(ctx context.Context, tx *sql.Tx) error {
				return repo.NewStaticActivationRepo(tx).Extend(ctx, d.ID, holder, abandonedSwitchTime)
			},
			confirmed: func(ctx context.Context, tx *sql.Tx) error {
				return repo.NewStaticActivationRepo(tx).Finish(ctx, d.ID, holder)
			},
		})
	}
	// Without the activation the switch, if there is one, is somebody
	// else's, and at a shutdown it is the next panel's.
	if err == nil || errors.Is(err, repo.ErrStaticActivationLost) || ctx.Err() != nil {
		return on, err
	}
	// Unlike Publish this also takes back a switch to release that it only
	// went on with: whoever made that one is gone, as the site is held.
	err = s.undoUnlessPublished(ctx, d.ID, release, err)
	if errors.Is(err, ErrVhostNotConfirmed) && s.suspended(ctx, d) {
		// The node serves every site of a suspended account as suspended.
		err = ErrAccountSuspended
	}
	return on, err
}

// switchOnNode has the node make release live, once it has the account's
// choice of earlier versions. When the answer is lost, the
// node is asked what it did.
func (s *Service) switchOnNode(ctx context.Context, d *models.Domain, release, holder uuid.UUID, acceptIncomplete bool) (*switchedRelease, error) {
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	node, tenant := nodeOf(account), account.ID.String()
	// The choice of earlier versions and the switch share the time.
	switchCtx, cancel := context.WithTimeout(ctx, s.switchTime)
	defer cancel()
	if err := s.sendRevisions(switchCtx, account, activatePushTime); err != nil {
		if errors.Is(err, ErrNodeUnavailable) && s.suspended(ctx, d) {
			return nil, ErrAccountSuspended
		}
		return nil, err
	}
	var resp *agentv1.ActivateSiteResponse
	var notAsked error
	err = s.onNode(switchCtx, node, s.switchTime, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		// Turning the site off removes the activation with it, so this
		// answers both whether the site is on and whether it is still ours.
		if notAsked = repo.NewStaticActivationRepo(s.db).Held(ctx, d.ID, holder); notAsked != nil {
			return notAsked
		}
		resp, err = client.Activate(ctx, &agentv1.ActivateSiteRequest{
			TenantId: tenant, Domain: d.Name, ReleaseId: release.String(), AcceptIncomplete: acceptIncomplete,
		})
		return err
	})
	switch {
	case notAsked != nil:
		return nil, notAsked
	case status.Code(err) == codes.Unimplemented:
		return nil, fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	case err == nil && resp.GetError() != nil:
		return nil, refusedVersion(resp.GetError())
	case err == nil && resp.GetRelease().GetLive() && resp.GetRelease().GetId() == release.String():
		return &switchedRelease{release: resp.GetRelease(), notices: cleanNotices(resp.GetNotices())}, nil
	case err == nil:
		err = errors.New("the node answered the activation without the version being live")
	}
	onNode, lerr := s.listReleases(ctx, node, tenant, d.Name)
	for _, r := range onNode {
		if r.GetLive() && r.GetId() == release.String() {
			return &switchedRelease{release: r, notices: []string{}}, nil
		}
	}
	if s.suspended(ctx, d) {
		return nil, ErrAccountSuspended
	}
	return nil, fmt.Errorf("%w: %w", ErrNodeUnavailable, errors.Join(err, lerr))
}

// refusedVersion sorts the node's refusal of a version. A code this panel
// does not know becomes DeployRefusedCode.
func refusedVersion(e *agentv1.SiteError) error {
	why := refusal(e)
	refused := &RefusedError{Why: DeployError{Code: why.Code, Message: why.Message, Line: why.Line}}
	switch why.Code {
	case ReleaseMissingCode:
		return ErrReleaseMissing
	case "release_live":
		return ErrReleaseLive
	case "config_invalid", "rules_rejected", "quota_exceeded", "path_conflict":
	case RevisionIncompleteCode:
		refused.Why.Paths, refused.Why.Count = cleanPaths(e.GetPaths()), clampInt32(e.GetCount())
	default:
		refused.Why.Code = DeployRefusedCode
	}
	return refused
}

// suspended reports whether the account of d is known to be suspended.
func (s *Service) suspended(ctx context.Context, d *models.Domain) bool {
	account, err := s.account(ctx, d)
	if err != nil {
		slog.WarnContext(ctx, "static site: look whether the account is suspended", "domain", d.Name, "error", err)
		return false
	}
	return account.EffectiveStatus() != models.StatusActive && account.Status != models.StatusDeleted
}

// whyLost says what took the site of d away from an activation.
func (s *Service) whyLost(ctx context.Context, d *models.Domain) error {
	domain, err := repo.NewDomainRepo(s.db).FindByID(ctx, d.ID)
	if err != nil {
		return err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return ErrDomainGone
	}
	on, err := s.IsOn(ctx, d.ID)
	if err != nil {
		return err
	}
	if !on {
		return ErrStaticSiteOff
	}
	return ErrSuperseded
}

// activationFailure is what the list of versions says of err. The code is
// empty when the site is gone, and known is false for an error of the panel
// itself.
func activationFailure(err error) (why repo.StaticDeployFailure, known bool) {
	var refused *RefusedError
	switch {
	case errors.As(err, &refused):
		return repo.StaticDeployFailure{Code: refused.Why.Code, Message: refused.Why.Message, Line: refused.Why.Line}, true
	case errors.Is(err, ErrStaticSiteOff), errors.Is(err, ErrDomainGone):
		return why, true
	case errors.Is(err, ErrReleaseMissing):
		why.Code = ReleaseMissingCode
	case errors.Is(err, ErrNodeUnsupported):
		why.Code = NodeUnsupportedCode
	case errors.Is(err, ErrNodeUnavailable):
		why.Code = NodeUnavailableCode
	case errors.Is(err, ErrVhostNotConfirmed), errors.Is(err, ErrSuperseded):
		// Another version that took its place is live, and then the list
		// does not say this. Without one the version was taken back by the
		// recovery of an earlier switch, for want of a confirmation.
		why.Code = VhostNotConfirmedCode
	case errors.Is(err, ErrAccountSuspended):
		why.Code = AccountSuspendedCode
	default:
		return repo.StaticDeployFailure{Code: InternalErrorCode}, false
	}
	why.Message = endMessages[why.Code]
	return why, true
}

// endActivation ends holder's activation that did not make its version live.
// The reason is kept for a site that serves none, whose list tells it; one
// that is served goes on with what it has. An activation that cannot be
// ended lasts until its time passes.
func (s *Service) endActivation(ctx context.Context, d *models.Domain, holder uuid.UUID, why repo.StaticDeployFailure) {
	ctx, cancel := context.WithTimeout(ctx, recordTime)
	defer cancel()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
		if err != nil || site == nil {
			return err // the activation went with the site
		}
		activations := repo.NewStaticActivationRepo(tx)
		if site.Confirmed || why.Code == "" {
			return activations.Drop(ctx, d.ID, holder)
		}
		return activations.Fail(ctx, d.ID, holder, why)
	})
	if err != nil && !errors.Is(err, repo.ErrStaticActivationLost) {
		slog.ErrorContext(ctx, "static site: end an activation", "domain", d.Name, "error", err)
	}
}

// releaseSite runs fn on the site's reservation with the site's row locked,
// also when ctx ended. When that fails the reservation lasts for its time.
func (s *Service) releaseSite(ctx context.Context, d *models.Domain, fn func(context.Context, *repo.StaticActivationRepo) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID); err != nil {
			return err
		}
		return fn(ctx, repo.NewStaticActivationRepo(tx))
	}); err != nil {
		slog.ErrorContext(ctx, "static site: release a site", "domain", d.Name, "error", err)
	}
}

// finishActivations finishes lost, the activations whose panel died, a few
// at a time.
func (s *Service) finishActivations(ctx context.Context, lost []models.StaticActivation) error {
	var running sync.WaitGroup
	failures := make([]error, len(lost))
	places := make(chan struct{}, maxAbandonedAtOnce)
	for i, a := range lost {
		places <- struct{}{}
		running.Go(func() {
			defer func() { <-places }()
			defer func() {
				if p := recover(); p != nil {
					slog.ErrorContext(ctx, "static site: panic while finishing an activation",
						"domain_id", a.DomainID, "panic", p, "stack", string(debug.Stack()))
					failures[i] = fmt.Errorf("finish the activation on %s: panic: %v", a.DomainID, p)
				}
			}()
			if err := s.finishActivation(ctx, a); err != nil {
				failures[i] = fmt.Errorf("finish the activation on %s: %w", a.DomainID, err)
			}
		})
	}
	running.Wait()
	return errors.Join(failures...)
}

// finishActivation finishes what a panel that died left of an activation.
// The first version of a site is made live after all, as the customer sees
// it running. A site that is served may have been switched on the node
// without the panel knowing: it follows the node, and no old wish is carried
// out on it. A deploy that came since decides for itself, and a removal is
// the customer's to ask for again.
func (s *Service) finishActivation(ctx context.Context, lost models.StaticActivation) error {
	holder := uuid.New()
	served := false
	var domain *models.Domain
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		activations := repo.NewStaticActivationRepo(tx)
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, lost.DomainID)
		if err != nil {
			return err
		}
		if site == nil {
			return repo.ErrStaticActivationLost
		}
		if domain, err = repo.NewDomainRepo(tx).FindByID(ctx, lost.DomainID); err != nil {
			return err
		}
		busy, err := repo.NewStaticDeployRepo(tx).SiteBusy(ctx, lost.DomainID)
		if err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted || busy || lost.Removing {
			domain = nil
			return activations.Drop(ctx, lost.DomainID, lost.Holder)
		}
		account, err := repo.NewAccountRepo(tx).FindByID(ctx, domain.AccountID)
		if err != nil {
			return fmt.Errorf("load account of %s: %w", domain.Name, err)
		}
		if account != nil && account.EffectiveStatus() != models.StatusActive && account.Status != models.StatusDeleted {
			return repo.ErrStaticActivationLost // suspended since it was listed
		}
		if served = site.Confirmed; served {
			return nil
		}
		return activations.TakeOver(ctx, lost.DomainID, lost.Holder, holder, activationTime)
	})
	if errors.Is(err, repo.ErrStaticActivationLost) {
		return nil // another panel was first, the site is off or the account waits
	}
	if err != nil || domain == nil {
		return err
	}
	if !served {
		// Whether the customer accepted missing files is not stored. The node
		// refuses then, and the list of versions says why.
		_, err := s.activate(ctx, domain, lost.Release, holder, false, make(chan switchedRelease, 1))
		return err
	}
	_, err = s.Sync(ctx, domain)
	if ctx.Err() != nil {
		return err
	}
	// Also when the node did not answer: the next reading of the versions
	// sets the panel right, and asking every few seconds helps nobody.
	return errors.Join(err, s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, lost.DomainID); err != nil {
			return err
		}
		return repo.NewStaticActivationRepo(tx).Drop(ctx, lost.DomainID, lost.Holder)
	}))
}

// DeleteRelease has the node delete release, a version of d that is not
// live. Deleting one that is gone succeeds. While a version of the site is
// being made live none is deleted: that one, the live one and the one the
// node goes back to when it fails are all needed. Like Activate it does not
// depend on ctx once accepted, if not nil, ran.
//
// A site that was turned off and on again, or whose first version was not
// confirmed, has none live, yet the node's link names one, which the node
// deletes only with the whole site. DeleteRelease does that when it is the
// only version, and answers ErrReleaseLinked when there are others.
func (s *Service) DeleteRelease(ctx context.Context, d *models.Domain, release uuid.UUID, accepted func()) error {
	if !eligible(d) {
		return ErrNotEligible
	}
	workCtx, end, err := s.work.start(ctx)
	if err != nil {
		return err
	}
	defer end()
	confirmed := false
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := lockDeletable(ctx, tx, d, release)
		if err != nil {
			return err
		}
		confirmed = site.Confirmed
		return nil
	}); err != nil {
		return err
	}
	if accepted != nil {
		accepted()
	}
	ctx, cancel := context.WithTimeout(workCtx, deleteTime)
	defer cancel()
	account, err := s.account(ctx, d)
	if err != nil {
		return err
	}
	var refused *agentv1.SiteError
	// The node takes one call of a site at a time and refuses to delete the
	// version it serves, so one made live since the checks above stays.
	err = s.onNode(ctx, nodeOf(account), s.switchTime, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		resp, err := client.DeleteRelease(ctx, &agentv1.DeleteSiteReleaseRequest{
			TenantId: account.ID.String(), Domain: d.Name, ReleaseId: release.String(),
		})
		refused = resp.GetError()
		return err
	})
	if err != nil {
		return nodeFailure(err)
	}
	if refused != nil {
		err := refusedVersion(refused)
		if confirmed || !errors.Is(err, ErrReleaseLive) {
			return err
		}
		return s.removeLinked(ctx, d, account, release)
	}
	// The version is gone, whether or not there is time left.
	ctx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancelRecord()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID); err != nil {
			return err
		}
		return repo.NewStaticDeployRepo(tx).MarkDeleted(ctx, d.ID, release)
	})
}

// lockDeletable is lockChangeable for a deletion of release, which nothing
// at work on the site may need.
func lockDeletable(ctx context.Context, tx *sql.Tx, d *models.Domain, release uuid.UUID) (*models.StaticSite, error) {
	site, err := lockChangeable(ctx, tx, d)
	if err != nil {
		return nil, err
	}
	activation, err := repo.NewStaticActivationRepo(tx).Find(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	// An unconfirmed switch that nobody works on is published again by the
	// next runner.
	if activation != nil && activation.Running ||
		!site.Confirmed && site.ActiveRelease != nil && *site.ActiveRelease == release {
		return nil, ErrActivationRunning
	}
	dep, err := repo.NewStaticDeployRepo(tx).FindByID(ctx, release)
	if err != nil {
		return nil, err
	}
	if dep != nil && dep.DomainID == d.ID && dep.State == models.StaticDeployApplying {
		return nil, ErrDeployRunning
	}
	return site, nil
}

// nodeFailure sorts the gRPC error of a call about versions.
func nodeFailure(err error) error {
	if status.Code(err) == codes.Unimplemented {
		return fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	}
	return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
}

// removeLinked removes the site of d from the node when release, which the
// node's link names, is its only version; the site stays on. It holds the
// site like an activation does, so no version arrives between the last look
// and the removal: a deploy waits, and activations are refused.
func (s *Service) removeLinked(ctx context.Context, d *models.Domain, account *models.Account, release uuid.UUID) error {
	node, tenant := nodeOf(account), account.ID.String()
	only := func() error {
		onNode, err := s.listReleases(ctx, node, tenant, d.Name)
		if err != nil {
			return nodeFailure(err)
		}
		for _, r := range onNode {
			if r.GetId() != release.String() {
				return ErrReleaseLinked
			}
		}
		return nil
	}
	// Looked at first without the reservation, which would replace the
	// reason of an activation that failed.
	if err := only(); err != nil {
		return err
	}
	holder := uuid.New()
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := lockDeletable(ctx, tx, d, release)
		if err != nil {
			return err
		}
		if site.Confirmed {
			return ErrReleaseLive // since the node was asked
		}
		busy, err := repo.NewStaticDeployRepo(tx).SiteBusy(ctx, d.ID)
		if err != nil {
			return err
		}
		if busy {
			return ErrDeployRunning
		}
		return repo.NewStaticActivationRepo(tx).StartRemoval(ctx, d.ID, release, holder, removalTime)
	}); errors.Is(err, repo.ErrStaticActivationRunning) {
		return ErrActivationRunning
	} else if err != nil {
		return err
	}
	free := func() {
		s.releaseSite(ctx, d, func(ctx context.Context, activations *repo.StaticActivationRepo) error {
			return activations.Drop(ctx, d.ID, holder)
		})
	}
	if err := only(); err != nil {
		free()
		return err
	}
	asked := false
	err := s.onNode(ctx, node, s.switchTime, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		if err := repo.NewStaticActivationRepo(s.db).Held(ctx, d.ID, holder); err != nil {
			return err
		}
		asked = true
		_, err := client.RemoveSite(ctx, &agentv1.RemoveSiteRequest{TenantId: tenant, Domain: d.Name})
		return err
	})
	switch {
	case errors.Is(err, repo.ErrStaticActivationLost):
		return s.whyLost(ctx, d)
	case err != nil:
		if !asked || refusesRemoval(err) {
			free()
		}
		return nodeFailure(err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID); err != nil {
			return err
		}
		if err := repo.NewStaticDeployRepo(tx).MarkDeleted(ctx, d.ID, release); err != nil {
			return err
		}
		return repo.NewStaticActivationRepo(tx).Drop(ctx, d.ID, holder)
	})
}

// refusesRemoval reports whether err is the node's own answer that it
// removed nothing. After any other error the call may still be at work.
func refusesRemoval(err error) bool {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.NotFound, codes.InvalidArgument, codes.Unimplemented:
		return true
	}
	return false
}
