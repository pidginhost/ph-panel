package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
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
	// defaultAnswerTime and one question to the node after it fit the 60
	// seconds a request has.
	defaultAnswerTime = 50 * time.Second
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
		case activation.Running && !r.Live:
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
// leaves nothing half done, and a Runner finishes what a panel that died
// left. The answer is the version the node serves in the end, which is
// another one when somebody else changed it meanwhile.
func (s *Service) Activate(ctx context.Context, d *models.Domain, release uuid.UUID) (*Activated, error) {
	if !eligible(d) {
		return nil, ErrNotEligible
	}
	holder := uuid.New()
	if err := s.claimActivation(ctx, d, release, holder); err != nil {
		return nil, err
	}
	type outcome struct {
		out *Activated
		err error
	}
	done, switched := make(chan outcome, 1), make(chan switchedRelease, 1)
	ctx = context.WithoutCancel(ctx)
	go func() {
		out, err := s.activate(ctx, d, release, holder, switched)
		done <- outcome{out, err}
	}()
	timer := time.NewTimer(s.answerTime)
	defer timer.Stop()
	select {
	case o := <-done:
		return o.out, o.err
	case <-timer.C:
		return s.stillActivating(ctx, d, release, switched), nil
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
	releases, err := s.Releases(ctx, d)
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
func (s *Service) claimActivation(ctx context.Context, d *models.Domain, release, holder uuid.UUID) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockChangeable(ctx, tx, d); err != nil {
			return err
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
	case account.Status != models.StatusActive:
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
// describes what is live. When ctx ends, it is left to the next panel.
func (s *Service) activate(ctx context.Context, d *models.Domain, release, holder uuid.UUID, switched chan<- switchedRelease) (*Activated, error) {
	on, err := s.makeLive(ctx, d, release, holder, switched)
	if err != nil && ctx.Err() != nil {
		return nil, err
	}
	if errors.Is(err, repo.ErrStaticActivationLost) {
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
		out := &Activated{Release: *live, Notices: []string{}}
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

// makeLive has the node switch to release and records it, with the roots for
// a site's first version. It returns what the node switched to, also with an
// error of what came after.
func (s *Service) makeLive(ctx context.Context, d *models.Domain, release, holder uuid.UUID, switched chan<- switchedRelease) (on *switchedRelease, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("make a version of %s live: panic: %v", d.Name, p)
		}
	}()
	on, err = s.switchOnNode(ctx, d, release, holder)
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
	err = s.undoUnlessPublished(ctx, d.ID, release, err)
	if errors.Is(err, ErrVhostNotConfirmed) && s.suspended(ctx, d) {
		// The node serves every site of a suspended account as suspended.
		err = ErrAccountSuspended
	}
	return on, err
}

// switchOnNode has the node make release live. When the answer is lost, the
// node is asked what it did.
func (s *Service) switchOnNode(ctx context.Context, d *models.Domain, release, holder uuid.UUID) (*switchedRelease, error) {
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	node, tenant := nodeOf(account), account.ID.String()
	var resp *agentv1.ActivateSiteResponse
	var notAsked error
	err = s.onNode(ctx, node, s.switchTime, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		// Turning the site off removes the activation with it, so this
		// answers both whether the site is on and whether it is still ours.
		if notAsked = repo.NewStaticActivationRepo(s.db).Held(ctx, d.ID, holder); notAsked != nil {
			return notAsked
		}
		resp, err = client.Activate(ctx, &agentv1.ActivateSiteRequest{TenantId: tenant, Domain: d.Name, ReleaseId: release.String()})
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
	switch why.Code {
	case ReleaseMissingCode:
		return ErrReleaseMissing
	case "release_live":
		return ErrReleaseLive
	case "config_invalid", "rules_rejected", "quota_exceeded", "path_conflict":
	default:
		why.Code = DeployRefusedCode
	}
	return &RefusedError{Why: DeployError{Code: why.Code, Message: why.Message, Line: why.Line}}
}

// suspended reports whether the account of d is known to be suspended.
func (s *Service) suspended(ctx context.Context, d *models.Domain) bool {
	account, err := s.account(ctx, d)
	if err != nil {
		slog.WarnContext(ctx, "static site: look whether the account is suspended", "domain", d.Name, "error", err)
		return false
	}
	return account.Status != models.StatusActive && account.Status != models.StatusDeleted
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
// out on it. A deploy that came since decides for itself.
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
		if domain == nil || domain.Status == models.DomainStatusDeleted || busy {
			domain = nil
			return activations.Drop(ctx, lost.DomainID, lost.Holder)
		}
		if served = site.Confirmed; served {
			return nil
		}
		return activations.TakeOver(ctx, lost.DomainID, lost.Holder, holder, activationTime)
	})
	if errors.Is(err, repo.ErrStaticActivationLost) {
		return nil // another panel was first, or the site is off
	}
	if err != nil || domain == nil {
		return err
	}
	if !served {
		_, err := s.activate(ctx, domain, lost.Release, holder, make(chan switchedRelease, 1))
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
// node goes back to when it fails are all needed.
func (s *Service) DeleteRelease(ctx context.Context, d *models.Domain, release uuid.UUID) error {
	if !eligible(d) {
		return ErrNotEligible
	}
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := lockChangeable(ctx, tx, d)
		if err != nil {
			return err
		}
		activation, err := repo.NewStaticActivationRepo(tx).Find(ctx, d.ID)
		if err != nil {
			return err
		}
		// An unconfirmed switch that nobody works on is published again by
		// the next runner.
		if activation != nil && activation.Running ||
			!site.Confirmed && site.ActiveRelease != nil && *site.ActiveRelease == release {
			return ErrActivationRunning
		}
		dep, err := repo.NewStaticDeployRepo(tx).FindByID(ctx, release)
		if err != nil {
			return err
		}
		if dep != nil && dep.DomainID == d.ID && dep.State == models.StaticDeployApplying {
			return ErrDeployRunning
		}
		return nil
	}); err != nil {
		return err
	}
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
	switch {
	case status.Code(err) == codes.Unimplemented:
		return fmt.Errorf("%w: %w", ErrNodeUnsupported, err)
	case err != nil:
		return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	case refused != nil:
		return refusedVersion(refused)
	}
	// The version is gone, whether or not the caller still waits.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID); err != nil {
			return err
		}
		return repo.NewStaticDeployRepo(tx).MarkDeleted(ctx, d.ID, release)
	})
}
