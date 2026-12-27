package staticsite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const (
	// defaultRevisionsLook bounds the question what earlier versions take. A
	// billing page has four seconds for everything it shows.
	defaultRevisionsLook = 2 * time.Second
	// revisionsAtOnce is how many accounts all panel processes together have
	// confirmed at a time.
	revisionsAtOnce = 4
	// revisionsPerNode is how many of them are on one node, which may be slow
	// or not answer at all.
	revisionsPerNode = 2
	// revisionsPushTime bounds the push of the choice, which may first wait
	// for other work on the account.
	revisionsPushTime = 2 * time.Minute
	// activatePushTime bounds that push before an Activate, which needs most
	// of the time the two share. It is one attempt of a push.
	activatePushTime = 10 * time.Second
	// applyRevisionsTime bounds ApplyRevisions. Only a call that gets through
	// all sites of the account says that they are settled.
	applyRevisionsTime = 15 * time.Minute
	// revisionsWorkTime ends all work on a claim before revisionsLease does,
	// after which another panel may start on it.
	revisionsWorkTime = revisionsPushTime + applyRevisionsTime + time.Minute
	revisionsLease    = revisionsWorkTime + 2*time.Minute
)

// revisionsDelays are the waits after each attempt the node did not confirm;
// the last one repeats.
var revisionsDelays = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// ErrConfirmationRequired: turning earlier versions off deletes them, which
// the customer has to confirm.
var ErrConfirmationRequired = errors.New("turning earlier versions off deletes them and has to be confirmed")

var (
	// errRevisionsUnsupported: the choice waits for a node that reports the
	// capability, which may take for ever.
	errRevisionsUnsupported = errors.New("the node does not report that it keeps earlier versions")
	// errChoiceChanged: the newer choice is due at once.
	errChoiceChanged = errors.New("the choice changed meanwhile")
)

// revisionsWork are the times of the work on earlier versions.
type revisionsWork struct {
	lookTime time.Duration
	delays   []time.Duration
}

// RevisionsView is an account's choice to keep earlier versions of its
// static sites, and what they take.
type RevisionsView struct {
	// Available is true when the account's node keeps earlier versions.
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
	// Keep is how many versions are kept per site.
	Keep uint32 `json:"keep"`
	// Pending is true until the node confirmed the choice.
	Pending bool `json:"pending"`
	// Versions and Bytes are over all sites of the account, nil when the node
	// did not say.
	Versions *uint32 `json:"versions"`
	Bytes    *uint64 `json:"bytes"`
	// Changed is set by a SetRevisions that stored another choice.
	Changed bool `json:"-"`
}

// WithWake sets what SetRevisions calls once a choice waits for the node.
// Without it the runner finds the choice at its next tick.
func (s *Service) WithWake(wake func()) *Service {
	s.wake = wake
	return s
}

// Revisions reports the account's choice and what its earlier versions take.
// A node that does not answer in a short time leaves the numbers out.
func (s *Service) Revisions(ctx context.Context, account *models.Account) (*RevisionsView, error) {
	choice, err := s.revisionsChoice(ctx, account)
	if errors.Is(err, ErrNodeUnsupported) {
		return &RevisionsView{}, nil
	}
	if err != nil {
		return nil, err
	}
	return s.viewRevisions(ctx, account, choice), nil
}

// SetRevisions stores whether the account keeps earlier versions of its
// sites. It does not wait for the node, which a Runner has confirm the
// choice. Turning it off deletes the versions and needs deleteVersions;
// repeating the stored choice needs nothing and changes nothing. Once the
// choice is stored there is no error, so the caller can log every change.
func (s *Service) SetRevisions(ctx context.Context, account *models.Account, enabled, deleteVersions bool) (*RevisionsView, error) {
	if account.EffectiveStatus() != models.StatusActive {
		return nil, ErrAccountSuspended
	}
	choice, err := s.revisionsChoice(ctx, account)
	if err != nil {
		return nil, err
	}
	changed := false
	// The stored choice is not written again: another request may have
	// changed it since, and this one has no confirmation for that.
	if choice.Enabled != enabled {
		if !enabled && !deleteVersions {
			return nil, ErrConfirmationRequired
		}
		if changed, err = repo.NewStaticRevisionsRepo(s.db).Set(ctx, account.ID, enabled); err != nil {
			return nil, err
		}
		choice.Enabled = enabled
		choice.Version++ // not confirmed yet
		if s.wake != nil {
			s.wake()
		}
	}
	view := s.viewRevisions(ctx, account, choice)
	view.Changed = changed
	return view, nil
}

// revisionsChoice returns the choice of an account, making the first one, or
// ErrNodeUnsupported when its node does not keep earlier versions. The node's
// last heartbeat counts whatever its age: a choice made while the node is
// down is applied once it is back.
func (s *Service) revisionsChoice(ctx context.Context, account *models.Account) (*models.StaticRevisions, error) {
	if account.NodeID == nil {
		return nil, ErrNodeUnsupported
	}
	health, err := repo.NewNodeHealthRepo(s.db).Get(ctx, *account.NodeID)
	if err != nil {
		return nil, fmt.Errorf("read what the node of %s supports: %w", account.ID, err)
	}
	if !health.HasCapability(models.StaticRevisionsCapability) {
		return nil, ErrNodeUnsupported
	}
	choices := repo.NewStaticRevisionsRepo(s.db)
	choice, err := choices.Find(ctx, account.ID)
	if err == nil && choice == nil {
		choice, err = choices.Decide(ctx, account.ID)
	}
	if err == nil && choice == nil {
		err = fmt.Errorf("account %s was removed", account.ID)
	}
	return choice, err
}

func (s *Service) viewRevisions(ctx context.Context, account *models.Account, choice *models.StaticRevisions) *RevisionsView {
	view := &RevisionsView{Available: true, Enabled: choice.Enabled, Keep: choice.Keep(), Pending: choice.Pending()}
	state, err := s.readRevisions(ctx, *account.NodeID, account.ID, s.revisions.lookTime)
	if err != nil {
		slog.WarnContext(ctx, "static sites: read what earlier versions take", "account_id", account.ID, "error", err)
		return view
	}
	if !state.GetSet() {
		return view // it did not look
	}
	versions, size := state.GetRevisions(), state.GetBytes()
	view.Versions, view.Bytes = &versions, &size
	return view
}

func (s *Service) readRevisions(ctx context.Context, node, account uuid.UUID, limit time.Duration) (*agentv1.RevisionsState, error) {
	var state *agentv1.RevisionsState
	err := s.onNode(ctx, node, limit, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		state, err = client.GetRevisions(ctx, &agentv1.GetRevisionsRequest{TenantId: account.String()})
		return err
	})
	return state, err
}

// sendRevisions has the node store the account's choice before a call that
// makes a version live, in at most limit. With an earlier choice the node
// would delete the version that is replaced, and without any it would use its
// release volume. A choice the node confirmed is not sent, nor is one to a node
// that does not keep earlier versions. An account without a choice gets its
// first one here, while the site it publishes is not yet one it had.
//
// After an error the caller must not go on. It is ErrNodeUnavailable when the
// node did not take the choice.
func (s *Service) sendRevisions(ctx context.Context, account *models.Account, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var sent int64
	for {
		// Read again after each push: the customer may have changed the
		// choice since the push read it.
		choice, err := s.revisionsChoice(ctx, account)
		if errors.Is(err, ErrNodeUnsupported) {
			return nil
		}
		if err != nil {
			return err
		}
		if !choice.Pending() || choice.Version == sent {
			return nil
		}
		if err := s.pushChoice(ctx, account, choice.Keep()); err != nil {
			return fmt.Errorf("%w: send the choice of earlier versions: %w", ErrNodeUnavailable, err)
		}
		sent = choice.Version
	}
}

// pushChoice sends the account and returns nil once the node has the setting
// keep. The node is not asked first whether it has it: a push that timed out
// may still wait there with an earlier choice, and only one sent after it is
// applied after it.
func (s *Service) pushChoice(ctx context.Context, account *models.Account, keep uint32) error {
	err := s.pushAccount(ctx, account)
	if !errors.Is(err, service.ErrAgentPushRejected) {
		return err
	}
	// A push also fails for a stage that has nothing to do with static sites,
	// and the node stores the setting all the same.
	state, asked := s.readRevisions(ctx, nodeOf(account), account.ID, s.nodeTimeout)
	if asked != nil || !state.GetSet() || state.GetKeep() != keep {
		return errors.Join(err, asked)
	}
	return nil
}

// confirmRevisions makes the first choice of the accounts whose node began to
// keep earlier versions, and starts on the choices the nodes have to confirm
// while there is a place. It does not wait for them.
func (r *Runner) confirmRevisions(ctx context.Context, running *sync.WaitGroup) error {
	choices := repo.NewStaticRevisionsRepo(r.svc.db)
	// Those that have a choice do not wait for the others.
	decided := choices.DecideMissing(ctx, r.svc.now().Add(-r.svc.staleAfter))
	claims, err := choices.Due(ctx, revisionsAtOnce, revisionsPerNode, revisionsLease)
	for _, claim := range claims {
		running.Go(func() {
			defer r.Wake() // a place is free
			r.confirmChoice(ctx, claim)
		})
	}
	return errors.Join(decided, err)
}

// confirmChoice has the node apply a claimed choice and ends the claim.
func (r *Runner) confirmChoice(ctx context.Context, claim repo.StaticRevisionsClaim) {
	log := r.log.With("account_id", claim.AccountID, "node_id", claim.NodeID, "enabled", claim.Enabled)
	workCtx, cancel := context.WithTimeout(ctx, revisionsWorkTime)
	err := r.svc.applyRevisions(workCtx, claim)
	cancel()

	endCtx, done := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer done()
	choices := repo.NewStaticRevisionsRepo(r.svc.db)
	if err == nil {
		if _, err := choices.Confirm(endCtx, claim); err != nil {
			// Its lease passes by itself, and the node is asked again.
			log.ErrorContext(ctx, "static sites: record that the node applied the choice of earlier versions", "error", err)
		}
		return
	}
	delay := time.Duration(0) // for the next panel when this one is stopping
	if ctx.Err() == nil {
		delay = r.svc.revisions.delays[min(claim.Attempts, len(r.svc.revisions.delays)-1)]
		level := slog.LevelWarn
		if errors.Is(err, errRevisionsUnsupported) || errors.Is(err, errChoiceChanged) {
			level = slog.LevelDebug // nothing is wrong
		}
		log.Log(ctx, level, "static sites: the choice of earlier versions is not confirmed, trying again",
			"attempt", claim.Attempts+1, "error", err)
	}
	if err := choices.Postpone(endCtx, claim, delay); err != nil {
		log.ErrorContext(ctx, "static sites: store the next attempt at the choice of earlier versions", "error", err)
	}
}

// applyRevisions has the node of a claimed choice store it and settle the
// account's sites with it. It returns nil only when the node says that it did
// both. Neither the account nor a transaction is held during the long call.
func (s *Service) applyRevisions(ctx context.Context, claim repo.StaticRevisionsClaim) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	account, err := repo.NewAccountRepo(s.db).FindByID(ctx, claim.AccountID)
	if err != nil {
		return fmt.Errorf("load account: %w", err)
	}
	if account == nil || nodeOf(account) != claim.NodeID {
		return errors.New("the account is no longer on the node")
	}
	if !nodeReports(ctx, s.db, account, models.StaticRevisionsCapability, s.now(), s.staleAfter) {
		return errRevisionsUnsupported
	}
	// A node that has the setting, as after an attempt that left a site
	// unsettled, is not sent the account again. No answer reads as without.
	state, err := s.readRevisions(ctx, claim.NodeID, claim.AccountID, s.nodeTimeout)
	if err != nil || !state.GetSet() || state.GetKeep() != claim.Keep() {
		if err := s.pushAccount(ctx, account); err != nil {
			return fmt.Errorf("send the account: %w", err)
		}
	}
	if err := s.onNode(ctx, claim.NodeID, applyRevisionsTime, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		// The node may have an earlier setting than the customer's now, and
		// would delete versions for it.
		choice, err := repo.NewStaticRevisionsRepo(s.db).Find(ctx, claim.AccountID)
		if err != nil {
			return err
		}
		if choice == nil || choice.Version != claim.Version {
			return errChoiceChanged
		}
		state, err = client.ApplyRevisions(ctx, &agentv1.ApplyRevisionsRequest{TenantId: claim.AccountID.String()})
		return err
	}); err != nil {
		return fmt.Errorf("apply the choice: %w", err)
	}
	switch {
	case !state.GetSet():
		return errors.New("the node does not have the choice")
	case state.GetKeep() != claim.Keep():
		return fmt.Errorf("the node keeps %d versions and not %d", state.GetKeep(), claim.Keep())
	case !state.GetSettled():
		return errors.New("the node has sites left to settle")
	}
	return nil
}

// pushAccount sends the account as it is stored and waits for the node. The
// event is delivered under the account's lock, so the last message has the
// last choice, and only while the account is on the node it names.
func (s *Service) pushAccount(ctx context.Context, account *models.Account) error {
	if s.events == nil {
		return ErrNodeUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, revisionsPushTime)
	defer cancel()
	ctx, result := service.SynchronousAgentPushes(ctx)
	s.events.Emit(ctx, service.Event{
		Type: service.EventAccountUpdated, AccountID: account.ID, NodeID: account.NodeID, Account: account,
		Replay: true, // the customer's webhooks are not told
	})
	return result()
}
