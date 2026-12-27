package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var (
	// ErrVhostNotConfirmed: the node did not say in time that it serves the
	// site's first version, and the switch was taken back.
	ErrVhostNotConfirmed = errors.New("the node did not confirm the static site")
	// ErrSuperseded: another version was published, or the site was turned
	// off and on again, while this version waited for its confirmation. What
	// is stored belongs to the other change.
	ErrSuperseded = errors.New("another version of the site was published")
	// errNotAbandoned: a site listed as abandoned was changed, or taken up
	// by another panel, since.
	errNotAbandoned = errors.New("the switch is no longer abandoned")
)

const (
	// defaultConfirmTime is how long the node has to serve a site's first
	// version after the push, asked every defaultConfirmPoll.
	defaultConfirmTime = time.Minute
	defaultConfirmPoll = 2 * time.Second
	// publishPushTime bounds the pushes of one switch, the site and every
	// parked domain. What it cuts off is left to the account repair.
	publishPushTime = 3 * time.Minute
	// takeBackTime bounds storing that a switch was taken back, which may
	// wait for a push that holds the account.
	takeBackTime = time.Minute
	// abandonedSwitchTime is the age at which a switch that nobody
	// confirmed, or whose undoing was not sent, has lost whoever worked on
	// it. It outlasts Publish: its pushes, the confirmation and the undoing.
	abandonedSwitchTime = 10 * time.Minute
	// maxAbandonedAtOnce bounds the abandoned switches one panel finishes
	// side by side, so that a node that does not answer holds up few others.
	maxAbandonedAtOnce = 4
)

// Release is one version of a site on the node.
type Release struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Files     uint32    `json:"files"`
	Bytes     uint64    `json:"bytes"`
	Note      string    `json:"note"`
	Live      bool      `json:"live"`
	Previous  bool      `json:"previous"`
	// StoredBytes is the space an earlier version takes by itself, and
	// Incomplete marks one that lacks files.
	StoredBytes uint64 `json:"stored_bytes"`
	Incomplete  bool   `json:"incomplete"`
	// Activation is set on the version that is being made live, or that
	// could not be made the site's first one.
	Activation *Activation `json:"activation,omitempty"`
}

// Publish records release, a version the node already made live, as the
// live version of d. For the first one it switches the document root of d
// and of the parked domains that follow it to the site's current link,
// pushes them and waits until the node serves the version; without that
// confirmation, or when ctx ends, everything goes back as it was and the
// error is ErrVhostNotConfirmed or ctx's. A switch to release that another
// call made is that call's to take back. A site already switched changes
// no root and pushes nothing. It takes up to publishPushTime and a minute
// more; should the panel die meanwhile, a Runner finishes it.
func (s *Service) Publish(ctx context.Context, d *models.Domain, release uuid.UUID) error {
	sw, err := s.switchRoots(ctx, d.ID, release, publishSteps{})
	if err != nil || sw == nil {
		return err
	}
	err = s.serve(ctx, sw, release, publishSteps{})
	if !sw.changed {
		return err
	}
	return s.undoUnlessPublished(ctx, d.ID, release, err)
}

// undoUnlessPublished takes the switch of the site to release back when err,
// the result of serve, leaves one, and returns err.
func (s *Service) undoUnlessPublished(ctx context.Context, domainID, release uuid.UUID, err error) error {
	if err == nil || errors.Is(err, ErrStaticSiteOff) || errors.Is(err, ErrDomainGone) || errors.Is(err, ErrSuperseded) {
		return err
	}
	backCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeBackTime)
	defer cancel()
	var back *takenBack
	if terr := s.inTx(backCtx, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(backCtx, domainID)
		if err != nil {
			return err
		}
		back, err = takeBack(backCtx, tx, site, release)
		return err
	}); terr != nil {
		return errors.Join(err, fmt.Errorf("take back the switch of %s: %w", domainID, terr))
	}
	s.pushTakenBack(ctx, back)
	return err
}

// publishSteps let a deploy take part in the transactions of publish. Each
// runs last in its transaction, with the site's row locked, and undoes the
// transaction with an error.
type publishSteps struct {
	// abandoned is the site as ListAbandoned returned it. Unless it still is
	// like that, switchRoots changes nothing and answers errNotAbandoned; the
	// switch then claims it, as it changes the row.
	abandoned *models.StaticSite
	// told says that an earlier attempt told the customer's webhooks of the
	// switch, so that pushing the same roots once more does not.
	told bool
	// switching runs when the roots are switched.
	switching func(context.Context, *sql.Tx) error
	// confirmed runs when the version is recorded as live.
	confirmed func(context.Context, *sql.Tx) error
}

func runStep(ctx context.Context, tx *sql.Tx, step func(context.Context, *sql.Tx) error) error {
	if step == nil {
		return nil
	}
	return step(ctx, tx)
}

// switchedSite is a site whose roots were switched, waiting for the node.
type switchedSite struct {
	account *models.Account
	domain  *models.Domain
	parked  []uuid.UUID
	mode    string
	// changed is set when the roots or the version were not stored so before.
	changed bool
	// again is set when the push repeats one the webhooks were told of.
	again bool
}

// publish switches and serves a site without taking anything back: after an
// error a switch may be left unconfirmed, and publishing the same release
// again goes on from there.
func (s *Service) publish(ctx context.Context, domainID, release uuid.UUID, steps publishSteps) error {
	sw, err := s.switchRoots(ctx, domainID, release, steps)
	if err != nil || sw == nil {
		return err
	}
	return s.serve(ctx, sw, release, steps)
}

// serve pushes a switched site and records the version once the node
// serves it.
func (s *Service) serve(ctx context.Context, sw *switchedSite, release uuid.UUID, steps publishSteps) error {
	pushCtx, cancel := context.WithTimeout(ctx, publishPushTime)
	defer cancel()
	awaited, result := service.AwaitedAgentPushes(pushCtx)
	err := s.emitUpdates(awaited, append([]uuid.UUID{sw.domain.ID}, sw.parked...), sw.again)
	if err := errors.Join(err, result()); err != nil {
		// A push also fails for a stage that has nothing to do with the
		// site. Only what the node serves decides.
		slog.WarnContext(ctx, "static site: push of the first version failed", "domain", sw.domain.Name, "error", err)
	}
	err = s.awaitVhost(ctx, sw, release)
	if err == nil {
		err = s.confirm(ctx, sw.domain.ID, release, steps)
	}
	// Also after a confirmation, which says nothing about the mode.
	s.pushIfReplaced(ctx, sw.domain.ID, sw.parked, func(stored storedSite) bool {
		site := stored.site
		return site != nil && site.ActiveRelease != nil && *site.ActiveRelease == release && site.SPAMode == sw.mode
	})
	return err
}

// confirm records that the node serves release.
func (s *Service) confirm(ctx context.Context, domainID, release uuid.UUID, steps publishSteps) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := s.publishedSite(ctx, tx, domainID, release)
		if err != nil {
			return err
		}
		site.Confirmed = true
		if err := repo.NewStaticSiteRepo(tx).Upsert(ctx, site); err != nil {
			return err
		}
		return runStep(ctx, tx, steps.confirmed)
	})
}

// storedSite is what the pushes of a site and its parked domains are built
// from.
type storedSite struct {
	site *models.StaticSite // nil when static hosting is off
	// roots are the document roots of the parked domains, then the site's.
	roots []string
}

func (s storedSite) same(other storedSite) bool {
	if s.site == nil || other.site == nil {
		return s.site == nil && other.site == nil && slices.Equal(s.roots, other.roots)
	}
	return s.site.UpdatedAt.Equal(other.site.UpdatedAt) && slices.Equal(s.roots, other.roots)
}

// unchangedSince says of a site that is on whether it is as stored at at.
func unchangedSince(at time.Time) func(storedSite) bool {
	return func(stored storedSite) bool { return stored.site != nil && stored.site.UpdatedAt.Equal(at) }
}

func (s *Service) storedSite(ctx context.Context, siteID uuid.UUID, parked []uuid.UUID) (storedSite, error) {
	ctx, cancel := context.WithTimeout(ctx, s.nodeTimeout)
	defer cancel()
	var stored storedSite
	var err error
	if stored.site, err = repo.NewStaticSiteRepo(s.db).Find(ctx, siteID); err != nil {
		return stored, err
	}
	domains := repo.NewDomainRepo(s.db)
	for _, id := range append(slices.Clone(parked), siteID) {
		d, err := domains.FindByID(ctx, id)
		if err != nil {
			return stored, err
		}
		root := "" // a domain that is gone has none
		if d != nil {
			root = d.DocumentRoot
		}
		stored.roots = append(stored.roots, root)
	}
	return stored, nil
}

// pushIfReplaced runs after a push of a site and parked. It sends what is
// stored when that is not as current expects any more, and reports whether
// it did: the site was turned off, perhaps on again, or got another version,
// mode or folder meanwhile. The push may have been built before the change
// and have reached the node after the pushes of it. So may the one sent
// here, which is checked as well.
func (s *Service) pushIfReplaced(ctx context.Context, siteID uuid.UUID, parked []uuid.UUID, current func(storedSite) bool) bool {
	ctx = context.WithoutCancel(ctx)
	for round := range 4 {
		stored, err := s.storedSite(ctx, siteID, parked)
		if err != nil {
			slog.ErrorContext(ctx, "static site: look up a site after a push", "domain_id", siteID, "error", err)
			return round > 0
		}
		if current(stored) {
			return round > 0
		}
		if round == 3 {
			break
		}
		ids := append(slices.Clone(parked), siteID)
		if stored.site != nil && stored.site.ActiveRelease != nil {
			ids = s.siteFirst(ctx, siteID, parked)
		}
		_ = s.pushAwaited(ctx, siteID, ids, true) // logged there
		current = stored.same
	}
	slog.WarnContext(ctx, "static site: the site kept changing while it was sent", "domain_id", siteID)
	return true
}

// switchRoots stores release as the live version and, in the same
// transaction, moves the site's root and those of its parked domains to
// the site's current link: a push that names the link always finds the
// version. A site the node confirmed before is done with that, and the
// answer is nil. Switching again the version that waits for its
// confirmation changes nothing.
func (s *Service) switchRoots(ctx context.Context, domainID, release uuid.UUID, steps publishSteps) (*switchedSite, error) {
	var sw *switchedSite
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites, domains := repo.NewStaticSiteRepo(tx), repo.NewDomainRepo(tx)
		site, err := sites.FindForUpdate(ctx, domainID)
		if err != nil {
			return err
		}
		if steps.abandoned != nil {
			if err := requireAbandoned(ctx, sites, *steps.abandoned); err != nil {
				return err
			}
		}
		if site == nil {
			return ErrStaticSiteOff
		}
		domain, err := domains.FindByID(ctx, domainID)
		if err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		before := site.ActiveRelease
		site.ActiveRelease = &release
		if site.Confirmed {
			if err := sites.Upsert(ctx, site); err != nil {
				return err
			}
			return runStep(ctx, tx, steps.confirmed)
		}
		account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, domain.AccountID)
		if err != nil {
			return fmt.Errorf("lock account of %s: %w", domain.Name, err)
		}
		if account == nil || account.Status == models.StatusDeleted {
			return ErrDomainGone
		}
		if account.EffectiveStatus() != models.StatusActive {
			return ErrAccountSuspended
		}
		if err := sites.MarkAccount(ctx, account.ID); err != nil {
			return err
		}
		if domain, err = domains.FindByIDForUpdate(ctx, domainID); err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		root := models.StaticDocumentRoot(domain.Name)
		if site.PreviousDocumentRoot == nil {
			previous := domain.DocumentRoot
			site.PreviousDocumentRoot = &previous
		}
		if err := sites.Upsert(ctx, site); err != nil {
			return err
		}
		changed := before == nil || *before != release || domain.DocumentRoot != root
		parked, err := moveRoots(ctx, domains, account.HomeDir, domain, root)
		if err != nil {
			return err
		}
		sw = &switchedSite{
			account: account, domain: domain, parked: parked, mode: site.SPAMode,
			changed: changed, again: steps.told && domain.DocumentRoot == root,
		}
		return runStep(ctx, tx, steps.switching)
	})
	if err != nil {
		return nil, err
	}
	return sw, nil
}

// publishedSite locks the site and returns it while release is still the
// version being published.
func (s *Service) publishedSite(ctx context.Context, tx *sql.Tx, domainID, release uuid.UUID) (*models.StaticSite, error) {
	site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, domainID)
	if err != nil {
		return nil, err
	}
	if err := checkPublishing(ctx, tx, site, domainID, release); err != nil {
		return nil, err
	}
	return site, nil
}

// stillPublishing is publishedSite without a lock.
func (s *Service) stillPublishing(ctx context.Context, domainID, release uuid.UUID) error {
	site, err := repo.NewStaticSiteRepo(s.db).Find(ctx, domainID)
	if err != nil {
		return err
	}
	return checkPublishing(ctx, s.db, site, domainID, release)
}

func checkPublishing(ctx context.Context, db repo.DBTX, site *models.StaticSite, domainID, release uuid.UUID) error {
	if site == nil {
		return ErrStaticSiteOff
	}
	domain, err := repo.NewDomainRepo(db).FindByID(ctx, domainID)
	if err != nil {
		return err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return ErrDomainGone
	}
	if site.ActiveRelease == nil || *site.ActiveRelease != release {
		return ErrSuperseded
	}
	return nil
}

// awaitVhost asks the node until it serves release with the static vhost
// loaded. It stops early when the site was turned off, switched to another
// version or its domain removed.
func (s *Service) awaitVhost(ctx context.Context, sw *switchedSite, release uuid.UUID) error {
	waitCtx, cancel := context.WithTimeout(ctx, s.confirmTime)
	defer cancel()
	ticker := time.NewTicker(s.confirmPoll)
	defer ticker.Stop()
	var last error
	for {
		resp, err := s.readSite(waitCtx, nodeOf(sw.account), sw.account.ID.String(), sw.domain.Name)
		if err == nil && resp.GetVhostLoaded() && resp.GetLive().GetId() == release.String() {
			return nil
		}
		last = err
		// A question the database did not answer is asked again.
		if err := s.stillPublishing(waitCtx, sw.domain.ID, release); errors.Is(err, ErrStaticSiteOff) ||
			errors.Is(err, ErrDomainGone) || errors.Is(err, ErrSuperseded) {
			return err
		}
		select {
		case <-waitCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			slog.WarnContext(ctx, "static site: first version not confirmed", "domain", sw.domain.Name,
				"release", release, "error", last)
			return ErrVhostNotConfirmed
		case <-ticker.C:
		}
	}
}

// takenBack is a switch that was undone and has to be pushed.
type takenBack struct {
	site   uuid.UUID
	parked []uuid.UUID
	// at is the site's updated_at as the undoing stored it. Any other says
	// that somebody changed the site since.
	at time.Time
	// again is set when the restored roots were sent before.
	again bool
}

// takeBack undoes the switch of site to release in the caller's
// transaction, which holds the site's row: the roots from before come
// back, and the site has no live version. It answers nil when there is
// nothing to undo: the node confirmed the switch, another version took its
// place, or the domain is gone.
//
// The site keeps its previous root until pushTakenBack knows that the node
// follows. An unconfirmed site with a previous root is thus a switch
// or an undoing that is not finished, and FinishAbandoned finds it.
func takeBack(ctx context.Context, tx *sql.Tx, site *models.StaticSite, release uuid.UUID) (*takenBack, error) {
	if site == nil || site.Confirmed || site.PreviousDocumentRoot == nil ||
		site.ActiveRelease == nil || *site.ActiveRelease != release {
		return nil, nil
	}
	domains := repo.NewDomainRepo(tx)
	domain, err := domains.FindByID(ctx, site.DomainID)
	if err != nil {
		return nil, err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return nil, nil
	}
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, domain.AccountID)
	if err != nil {
		return nil, fmt.Errorf("lock account of %s: %w", domain.Name, err)
	}
	if account == nil || account.Status == models.StatusDeleted {
		return nil, nil
	}
	if domain, err = domains.FindByIDForUpdate(ctx, domain.ID); err != nil {
		return nil, err
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return nil, nil
	}
	parked, err := moveRoots(ctx, domains, account.HomeDir, domain, *site.PreviousDocumentRoot)
	if err != nil {
		return nil, err
	}
	site.ActiveRelease = nil
	if err := repo.NewStaticSiteRepo(tx).Upsert(ctx, site); err != nil {
		return nil, err
	}
	return &takenBack{site: site.DomainID, parked: parked, at: site.UpdatedAt}, nil
}

// pushTakenBack sends the restored roots, whether or not the caller still
// waits: the stored change stands. The site's previous root is cleared once
// the node is known to follow. Until then the undoing stays unfinished, and
// FinishAbandoned sends it again: a refused push has no other repair, and
// that of one that did not arrive ends with the panel.
func (s *Service) pushTakenBack(ctx context.Context, back *takenBack) {
	if back == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	err := s.pushParkedFirst(ctx, back.site, back.parked, back.again)
	// Whatever the push answered, it may have reached the node.
	if s.pushIfReplaced(ctx, back.site, back.parked, unchangedSince(back.at)) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, takeBackTime)
	defer cancel()
	if err == nil {
		err = s.leftStatic(ctx, back)
	}
	if err != nil {
		slog.WarnContext(ctx, "static site: the node may still serve a version that was taken back",
			"domain_id", back.site, "error", err)
		return
	}
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		site, err := sites.FindForUpdate(ctx, back.site)
		if err != nil || site == nil || !site.UpdatedAt.Equal(back.at) {
			return err // changed since: what the node said is about before
		}
		site.PreviousDocumentRoot = nil
		return sites.Upsert(ctx, site)
	}); err != nil {
		slog.ErrorContext(ctx, "static site: record the undoing of a switch", "domain_id", back.site, "error", err)
	}
}

// leftStatic returns nil when the node has no static vhost loaded for the
// site of back and its parked domains. That is the whole answer only after
// a push that succeeded: the node reports a vhost as not loaded from the
// moment it is written otherwise, also when nginx could not be reloaded.
func (s *Service) leftStatic(ctx context.Context, back *takenBack) error {
	domains := repo.NewDomainRepo(s.db)
	for _, id := range append([]uuid.UUID{back.site}, back.parked...) {
		domain, err := domains.FindByID(ctx, id)
		if err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			continue
		}
		account, err := s.account(ctx, domain)
		if err != nil {
			return err
		}
		if account.Kind == models.KindStatic && domain.Type == models.DomainTypeParked {
			continue
		}
		resp, err := s.readSite(ctx, nodeOf(account), account.ID.String(), domain.Name)
		if err != nil {
			return fmt.Errorf("ask what is served for %s: %w", domain.Name, err)
		}
		if resp.GetVhostLoaded() {
			return fmt.Errorf("the static vhost of %s is still loaded", domain.Name)
		}
	}
	return nil
}

// FinishAbandoned finishes the switches whose panel died: of an Activate
// (see finishActivation), of a Publish no deploy brings back, or of an
// undoing the node did not follow. A version that was being published is
// published again, and taken back if the node still does not confirm it.
// When ctx ends, what is not finished is left to the next panel.
func (s *Service) FinishAbandoned(ctx context.Context) error {
	sites, err := repo.NewStaticSiteRepo(s.db).ListAbandoned(ctx, abandonedSwitchTime)
	if err != nil {
		return err
	}
	var (
		mu       sync.Mutex
		failures []error
		running  sync.WaitGroup
	)
	lost, err := repo.NewStaticActivationRepo(s.db).ListLost(ctx)
	if err != nil {
		failures = append(failures, err) // the sites do not wait for it
	}
	running.Go(func() {
		if err := s.finishActivations(ctx, lost); err != nil {
			mu.Lock()
			defer mu.Unlock()
			failures = append(failures, err)
		}
	})
	places := make(chan struct{}, maxAbandonedAtOnce)
	for _, site := range sites {
		places <- struct{}{}
		running.Go(func() {
			defer func() { <-places }()
			if err := s.finishAbandoned(ctx, site); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failures = append(failures, fmt.Errorf("finish the switch of %s: %w", site.DomainID, err))
			}
		})
	}
	running.Wait()
	return errors.Join(failures...)
}

// finishAbandoned finishes the switch of site, as it was listed. Its turn
// may come minutes later, so the site is claimed first, and left alone when
// it changed.
func (s *Service) finishAbandoned(ctx context.Context, site models.StaticSite) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if site.ActiveRelease == nil {
		back, err := s.claimUndoing(ctx, site)
		if err == nil {
			s.pushTakenBack(ctx, back)
		}
		return ignoreNotAbandoned(err)
	}
	sw, err := s.switchRoots(ctx, site.DomainID, *site.ActiveRelease, publishSteps{abandoned: &site})
	if err != nil {
		return ignoreNotAbandoned(err) // not claimed, so not this panel's to undo
	}
	err = s.serve(ctx, sw, *site.ActiveRelease, publishSteps{})
	if ctx.Err() != nil {
		return err
	}
	return s.undoUnlessPublished(ctx, site.DomainID, *site.ActiveRelease, err)
}

func ignoreNotAbandoned(err error) error {
	if errors.Is(err, errNotAbandoned) {
		return nil
	}
	return err
}

// claimUndoing takes up an abandoned undoing: storing the site again keeps
// it from every other panel for abandonedSwitchTime.
func (s *Service) claimUndoing(ctx context.Context, listed models.StaticSite) (*takenBack, error) {
	back := &takenBack{site: listed.DomainID, again: true}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		site, err := sites.FindForUpdate(ctx, listed.DomainID)
		if err != nil {
			return err
		}
		if err := requireAbandoned(ctx, sites, listed); err != nil {
			return err
		}
		if err := sites.Upsert(ctx, site); err != nil {
			return err
		}
		back.at = site.UpdatedAt
		parked, err := repo.NewDomainRepo(tx).ListParkedOn(ctx, listed.DomainID)
		for _, p := range parked {
			back.parked = append(back.parked, p.ID)
		}
		return err
	})
	return back, err
}

// requireAbandoned returns errNotAbandoned unless the site is still as it
// was listed. The caller holds the site's row.
func requireAbandoned(ctx context.Context, sites *repo.StaticSiteRepo, listed models.StaticSite) error {
	still, err := sites.StillAbandoned(ctx, listed)
	if err == nil && !still {
		err = errNotAbandoned
	}
	return err
}

// Sync reads the versions of d from the node, newest first, and makes the
// panel follow them: the live version of a published site, and the state
// of the deploys whose versions are live, kept or gone. A site that is off
// or not yet published has no live version, whatever the node's link says,
// and one that is off is only read. Versions change under Sync only
// through the panel, which changes the site's row: then it asks again.
func (s *Service) Sync(ctx context.Context, d *models.Domain) ([]Release, error) {
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	for range 3 {
		before, err := repo.NewStaticSiteRepo(s.db).Find(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		onNode, err := s.listReleases(ctx, nodeOf(account), account.ID.String(), d.Name)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
		}
		published := before != nil && before.Confirmed
		current, err := s.storeReleases(ctx, d.ID, before, onNode)
		if err != nil {
			return nil, err
		}
		if current {
			return s.describeReleases(ctx, d, onNode, published)
		}
	}
	return nil, fmt.Errorf("read the versions of %s: the site kept changing", d.Name)
}

// storeReleases records what the node said when the site is still as it
// was before the question, and reports whether it is.
func (s *Service) storeReleases(ctx context.Context, domainID uuid.UUID, before *models.StaticSite, onNode []*agentv1.SiteRelease) (bool, error) {
	current := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		site, err := sites.FindForUpdate(ctx, domainID)
		if err != nil {
			return err
		}
		if site == nil || before == nil {
			current = site == nil && before == nil
			return nil
		}
		if !site.UpdatedAt.Equal(before.UpdatedAt) {
			return nil
		}
		current = true
		live, present := releaseIDs(onNode)
		if !site.Confirmed {
			live = nil
		}
		if live != nil && (site.ActiveRelease == nil || *site.ActiveRelease != *live) {
			site.ActiveRelease = live
			if err := sites.Upsert(ctx, site); err != nil {
				return err
			}
		}
		deploys := repo.NewStaticDeployRepo(tx)
		if err := deploys.SyncReleases(ctx, domainID, live, present); err != nil || live == nil {
			return err
		}
		for _, r := range onNode {
			if r.GetLive() {
				return deploys.RecordSize(ctx, *live, clampInt32(r.GetFiles()), clampInt64(r.GetBytes()))
			}
		}
		return nil
	})
	return current, err
}

// releaseIDs are the versions the panel can name. One made over SFTP may
// have any name; it has no deploy.
func releaseIDs(onNode []*agentv1.SiteRelease) (live *uuid.UUID, present []uuid.UUID) {
	for _, r := range onNode {
		id, err := uuid.Parse(r.GetId())
		if err != nil || id == uuid.Nil {
			continue
		}
		present = append(present, id)
		if r.GetLive() {
			live = &id
		}
	}
	return live, present
}

func (s *Service) describeReleases(ctx context.Context, d *models.Domain, onNode []*agentv1.SiteRelease, published bool) ([]Release, error) {
	deploys, err := repo.NewStaticDeployRepo(s.db).ListByDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	notes := map[string]string{}
	for _, dep := range deploys {
		notes[dep.ID.String()] = dep.Note
	}
	out := []Release{}
	for _, r := range onNode {
		out = append(out, newRelease(r, notes[r.GetId()], published))
	}
	return out, nil
}

func newRelease(r *agentv1.SiteRelease, note string, published bool) Release {
	rel := Release{
		ID: r.GetId(), Files: r.GetFiles(), Bytes: r.GetBytes(), Note: note,
		Live: published && r.GetLive(), Previous: r.GetPrevious(),
		StoredBytes: r.GetStoredBytes(), Incomplete: r.GetIncomplete(),
	}
	if r.GetCreatedAt() != nil {
		rel.CreatedAt = r.GetCreatedAt().AsTime()
	}
	return rel
}

// listReleases asks the node for the versions of domain, within
// nodeTimeout.
func (s *Service) listReleases(ctx context.Context, node uuid.UUID, tenant, domain string) ([]*agentv1.SiteRelease, error) {
	var releases []*agentv1.SiteRelease
	err := s.onNode(ctx, node, s.nodeTimeout, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		resp, err := client.ListReleases(ctx, &agentv1.ListSiteReleasesRequest{TenantId: tenant, Domain: domain})
		releases = resp.GetReleases()
		return err
	})
	return releases, err
}
