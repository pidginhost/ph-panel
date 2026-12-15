package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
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
}

// Publish records release, a version the node already made live, as the
// live version of d. For the first one it switches the document root of d
// and of the parked domains that follow it to the site's current link,
// pushes them and waits until the node serves the version; without that
// confirmation, or when ctx ends, everything goes back as it was and the
// error is ErrVhostNotConfirmed or ctx's. A site already switched changes
// no root and pushes nothing. It takes up to publishPushTime and a minute
// more; should the panel die meanwhile, a Runner finishes it.
func (s *Service) Publish(ctx context.Context, d *models.Domain, release uuid.UUID) error {
	err := s.publish(ctx, d.ID, release, publishSteps{})
	if err == nil || errors.Is(err, ErrStaticSiteOff) || errors.Is(err, ErrDomainGone) || errors.Is(err, ErrSuperseded) {
		return err
	}
	backCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeBackTime)
	defer cancel()
	var back *takenBack
	if terr := s.inTx(backCtx, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(backCtx, d.ID)
		if err != nil {
			return err
		}
		back, err = takeBack(backCtx, tx, site, release)
		return err
	}); terr != nil {
		return errors.Join(err, fmt.Errorf("take back the switch of %s: %w", d.Name, terr))
	}
	s.pushTakenBack(ctx, back)
	return err
}

// publishSteps let a deploy take part in the transactions of publish. Each
// runs last in its transaction, with the site's row locked, and undoes the
// transaction with an error.
type publishSteps struct {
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
}

// publish is Publish without taking anything back: after an error a switch
// may be left unconfirmed, and publishing the same release again goes on
// from there.
func (s *Service) publish(ctx context.Context, domainID, release uuid.UUID, steps publishSteps) error {
	sw, err := s.switchRoots(ctx, domainID, release, steps)
	if err != nil || sw == nil {
		return err
	}
	pushCtx, cancel := context.WithTimeout(ctx, publishPushTime)
	defer cancel()
	awaited, result := service.AwaitedAgentPushes(pushCtx)
	s.emitUpdates(awaited, append([]uuid.UUID{domainID}, sw.parked...))
	if err := result(); err != nil {
		// A push also fails for a stage that has nothing to do with the
		// site. Only what the node serves decides.
		slog.WarnContext(ctx, "static site: push of the first version failed", "domain", sw.domain.Name, "error", err)
	}
	err = s.awaitVhost(ctx, sw, release)
	if err == nil {
		err = s.confirm(ctx, domainID, release, steps)
	}
	if err != nil {
		s.pushIfReplaced(ctx, sw, release)
	}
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

// pushIfReplaced sends the stored state of a site that is no longer
// switched to release: it was turned off, perhaps on again, or another
// version took its place while publish waited. The push of the switch may
// have been built before that and have reached the node after the pushes of
// the other change.
func (s *Service) pushIfReplaced(ctx context.Context, sw *switchedSite, release uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.nodeTimeout)
	defer cancel()
	site, err := repo.NewStaticSiteRepo(s.db).Find(ctx, sw.domain.ID)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "static site: look up a site after an unfinished switch", "domain", sw.domain.Name, "error", err)
	case site == nil || site.ActiveRelease == nil:
		s.pushParkedFirst(ctx, sw.domain.ID, sw.parked)
	case *site.ActiveRelease != release:
		s.pushSiteFirst(ctx, sw.domain.ID)
	}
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
		if account.Status != models.StatusActive {
			return ErrAccountSuspended
		}
		if domain, err = domains.FindByIDForUpdate(ctx, domainID); err != nil {
			return err
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		if site.PreviousDocumentRoot == nil {
			previous := domain.DocumentRoot
			site.PreviousDocumentRoot = &previous
		}
		if err := sites.Upsert(ctx, site); err != nil {
			return err
		}
		parked, err := moveRoots(ctx, domains, account.HomeDir, domain, models.StaticDocumentRoot(domain.Name))
		if err != nil {
			return err
		}
		sw = &switchedSite{account: account, domain: domain, parked: parked}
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
}

// takeBack undoes the switch of site to release in the caller's
// transaction, which holds the site's row: the roots from before come
// back, and the site has no live version. It answers nil when there is
// nothing to undo: the node confirmed the switch, another version took its
// place, or the domain is gone.
//
// The site keeps its previous root until pushTakenBack has sent the
// restored ones. An unconfirmed site with a previous root is thus a switch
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
	return &takenBack{site: site.DomainID, parked: parked}, nil
}

// pushTakenBack sends the restored roots, whether or not the caller still
// waits: the stored change stands. A push that failed is left to the
// account repair, as every push is.
func (s *Service) pushTakenBack(ctx context.Context, back *takenBack) {
	if back == nil {
		return
	}
	s.pushParkedFirst(ctx, back.site, back.parked)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeBackTime)
	defer cancel()
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		site, err := sites.FindForUpdate(ctx, back.site)
		if err != nil || site == nil || site.Confirmed || site.ActiveRelease != nil {
			return err // turned off or switched again since
		}
		site.PreviousDocumentRoot = nil
		return sites.Upsert(ctx, site)
	}); err != nil {
		slog.ErrorContext(ctx, "static site: record that an undone switch was sent", "domain_id", back.site, "error", err)
	}
}

// FinishAbandoned finishes the switches whose panel died: of a Publish no
// deploy brings back, or of an undoing that was not sent. A version that
// was being published is published again, and taken back if the node still
// does not confirm it.
func (s *Service) FinishAbandoned(ctx context.Context) error {
	sites, err := repo.NewStaticSiteRepo(s.db).ListAbandoned(ctx, abandonedSwitchTime)
	if err != nil {
		return err
	}
	var failures []error
	for _, site := range sites {
		if err := s.finishAbandoned(ctx, site); err != nil {
			failures = append(failures, fmt.Errorf("finish the switch of %s: %w", site.DomainID, err))
		}
	}
	return errors.Join(failures...)
}

func (s *Service) finishAbandoned(ctx context.Context, site models.StaticSite) error {
	if site.ActiveRelease == nil {
		parked, err := repo.NewDomainRepo(s.db).ListParkedOn(ctx, site.DomainID)
		if err != nil {
			return err
		}
		back := &takenBack{site: site.DomainID}
		for _, p := range parked {
			back.parked = append(back.parked, p.ID)
		}
		s.pushTakenBack(ctx, back)
		return nil
	}
	domain, err := repo.NewDomainRepo(s.db).FindByID(ctx, site.DomainID)
	if err != nil || domain == nil {
		return err
	}
	return s.Publish(ctx, domain, *site.ActiveRelease)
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
		return repo.NewStaticDeployRepo(tx).SyncReleases(ctx, domainID, live, present)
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
		rel := Release{
			ID: r.GetId(), Files: r.GetFiles(), Bytes: r.GetBytes(), Note: notes[r.GetId()],
			Live: published && r.GetLive(), Previous: r.GetPrevious(),
		}
		if r.GetCreatedAt() != nil {
			rel.CreatedAt = r.GetCreatedAt().AsTime()
		}
		out = append(out, rel)
	}
	return out, nil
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
