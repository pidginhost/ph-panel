package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var (
	// ErrNodeUnsupported: the account's node has not reported the static
	// site capability on a fresh heartbeat.
	ErrNodeUnsupported = errors.New("the node does not serve static sites")
	// ErrNodeUnavailable: a question only the node can answer got no answer.
	ErrNodeUnavailable = errors.New("the node did not answer")
	// ErrDomainHasApp: an application or WordPress lives in the domain's
	// document root, which a deploy would replace.
	ErrDomainHasApp = errors.New("the domain has an installed application")
	// ErrNotEligible: only a main or addon domain can be a static site; a
	// parked domain follows its target.
	ErrStaticAccount = errors.New("static_account")
	ErrNotEligible   = errors.New("only a main or addon domain can be a static site")
	// ErrInvalidSPAMode: client-side routing is auto, on or off.
	ErrInvalidSPAMode = errors.New("client-side routing must be auto, on or off")
	// ErrDomainGone: the domain was removed while the request ran.
	ErrDomainGone = errors.New("the domain was removed")
	// ErrReleasesKept: Disable turned the feature off, but the node did not
	// delete the versions.
	ErrReleasesKept = errors.New("static hosting is off, but its versions were not deleted")
)

// errSiteOnAgain stops deleting the versions of a site turned on again.
var errSiteOnAgain = errors.New("static hosting was turned on again")

// Upload limits. Large archives require explicit operator opt-in. A slice is
// always at most SliceBytes.
const (
	DefaultArchiveBytes int64 = 512 << 20
	MaxArchiveBytes     int64 = 1100 << 20
	MaxExtractedBytes   int64 = 2 << 30
	MaxEntries                = 50000
	SliceBytes          int64 = 16 << 20
)

// Limits are the upload limits of the next deploy.
type Limits struct {
	ArchiveBytes   int64 `json:"archive_bytes"`
	ExtractedBytes int64 `json:"extracted_bytes"`
	Entries        int   `json:"entries"`
	SliceBytes     int64 `json:"slice_bytes"`
}

// DefaultLimits are the limits without operator settings.
func DefaultLimits() Limits {
	return Limits{ArchiveBytes: DefaultArchiveBytes, ExtractedBytes: MaxExtractedBytes, Entries: MaxEntries, SliceBytes: SliceBytes}
}

// WarningNodeUnavailable is the status warning when the node did not say
// what it serves.
const WarningNodeUnavailable = "node_unavailable"

// SiteRemovedCode ends a deploy whose site was turned off or deleted.
const SiteRemovedCode = "site_removed"

const (
	// defaultNodeTimeout bounds each question to the node, so the status
	// call and the application check answer in a short time.
	defaultNodeTimeout = 5 * time.Second
	// removeTimeout bounds RemoveSite, which deletes every version. It
	// outlasts the node's own limit of two minutes, after which the node
	// says that it was cut off.
	removeTimeout = 130 * time.Second
	// wordPressInstallWindow outlasts the longest WordPress install request
	// (tenant push 30 s, database push 30 s, the HTTPS probe, install 90 s).
	// A WordPress row younger than this counts as an application even
	// before its wp-config.php exists: the install may still be writing it.
	wordPressInstallWindow = 5 * time.Minute
)

// FileDialer opens the FileService of the agent on nodeID. The caller must
// call the returned close function when done.
type FileDialer func(ctx context.Context, nodeID uuid.UUID) (agentv1.FileServiceClient, func() error, error)

// Service turns static hosting on and off and reports its state.
//
// Lock order, shared with whoever finishes or applies a deploy: the
// domain's static_sites row, then the account row, then domain rows, then
// deploy rows.
type Service struct {
	namePolicy  *service.DomainNamePolicy
	db          *sql.DB
	limits      *service.LimitChecker
	events      *service.EventDispatcher
	dialSites   SiteDialer
	dialFiles   FileDialer
	staleAfter  time.Duration
	nodeTimeout time.Duration
	// confirmTime and confirmPoll are how long and how often Publish asks
	// the node for a site's first version.
	confirmTime time.Duration
	confirmPoll time.Duration
	// clearTime is how long a Runner tries to remove a version whose site
	// was turned off.
	clearTime time.Duration
	// answerTime is how long Activate waits for the outcome before it
	// answers without one, and switchTime how long the node has to switch to
	// a version or to delete one within a request.
	answerTime time.Duration
	// lookTime bounds the reading of the versions after answerTime.
	lookTime   time.Duration
	switchTime time.Duration
	folders    folderRemoval
	revisions  revisionsWork
	// wake starts the runner's next look for work.
	wake func()
	now  func() time.Time
	work work
}

// NewService builds the service. A nil dialer reads as a node that does not
// answer. staleAfter is the heartbeat age after which a node's capabilities
// no longer count.
func NewService(db *sql.DB, events *service.EventDispatcher, limits *service.LimitChecker, sites SiteDialer, files FileDialer, staleAfter time.Duration) *Service {
	return &Service{
		db:          db,
		namePolicy:  service.NewDomainNamePolicy(db, nil),
		limits:      limits,
		events:      events,
		dialSites:   sites,
		dialFiles:   files,
		staleAfter:  staleAfter,
		nodeTimeout: defaultNodeTimeout,
		confirmTime: defaultConfirmTime,
		confirmPoll: defaultConfirmPoll,
		clearTime:   defaultClearTime,
		answerTime:  defaultAnswerTime,
		lookTime:    defaultLookTime,
		switchTime:  defaultSwitchTime,
		folders:     folderRemoval{limit: defaultFolderTime, margin: defaultFolderMargin},
		revisions:   revisionsWork{lookTime: defaultRevisionsLook, delays: revisionsDelays},
		now:         time.Now,
		work:        newWork(),
	}
}

// Status is what GET /static-site answers.
type Status struct {
	// Available is true when the account's node reported the capability on
	// a fresh heartbeat.
	Available    bool         `json:"available"`
	Enabled      bool         `json:"enabled"`
	SPAMode      string       `json:"spa_mode"`
	DocumentRoot string       `json:"document_root"`
	Live         *LiveRelease `json:"live"`
	Settings     *Settings    `json:"settings"`
	Warning      string       `json:"warning"`
	Limits       Limits       `json:"limits"`
	// UnlinkedParked names the parked domains that serve the site's folder
	// without following the site, so the customer can link them.
	UnlinkedParked []string `json:"unlinked_parked"`
}

// LiveRelease is the version the node serves.
type LiveRelease struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Files     uint32    `json:"files"`
	Bytes     uint64    `json:"bytes"`
	Note      string    `json:"note"`
}

// Settings are the settings in force on the node.
type Settings struct {
	SPA         SPASetting `json:"spa"`
	NotFound    string     `json:"not_found"`
	Redirects   uint32     `json:"redirects"`
	HeaderRules uint32     `json:"header_rules"`
	HasFile     bool       `json:"has_file"`
}

// SPASetting is client-side routing and where it comes from: file, panel
// or auto.
type SPASetting struct {
	Value  bool   `json:"value"`
	Source string `json:"source"`
}

func validSPAMode(mode string) bool {
	switch mode {
	case models.StaticSPAModeAuto, models.StaticSPAModeOn, models.StaticSPAModeOff:
		return true
	}
	return false
}

func eligible(d *models.Domain) bool {
	return d.Type == models.DomainTypeMain || d.Type == models.DomainTypeAddon
}

// IsOn reports whether the domain has static hosting turned on.
func (s *Service) IsOn(ctx context.Context, domainID uuid.UUID) (bool, error) {
	site, err := repo.NewStaticSiteRepo(s.db).Find(ctx, domainID)
	return site != nil, err
}

// Status reports the feature on d, any type of domain. When the feature is
// on it asks the node what it serves; a node that does not answer in a
// short time leaves live and settings empty with a warning.
func (s *Service) Status(ctx context.Context, d *models.Domain) (*Status, error) {
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	site, err := repo.NewStaticSiteRepo(s.db).Find(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	limits, err := LoadLimits(ctx, repo.NewSystemSettingsRepo(s.db))
	if err != nil {
		return nil, err
	}
	st := &Status{
		Available:    s.available(ctx, account),
		Enabled:      site != nil,
		SPAMode:      models.StaticSPAModeAuto,
		DocumentRoot: d.DocumentRoot,
		Limits:       limits,
	}
	if st.UnlinkedParked, err = s.unlinkedParked(ctx, account, d, site); err != nil {
		return nil, err
	}
	if site == nil {
		return st, nil
	}
	st.SPAMode = site.SPAMode
	resp, err := s.readSite(ctx, nodeOf(account), account.ID.String(), d.Name)
	if err != nil {
		slog.WarnContext(ctx, "static site status: node did not answer", "domain", d.Name, "error", err)
		st.Warning = WarningNodeUnavailable
		return st, nil
	}
	st.Warning = resp.GetWarning()
	// The node's link names a version also while the site serves none.
	if live := resp.GetLive(); live != nil && site.Confirmed {
		if st.Live, err = s.liveRelease(ctx, d, live); err != nil {
			return nil, err
		}
	}
	if set := resp.GetSettings(); set != nil {
		st.Settings = &Settings{
			SPA:         SPASetting{Value: set.GetSpa(), Source: set.GetSpaSource()},
			NotFound:    set.GetNotFound(),
			Redirects:   set.GetRedirects(),
			HeaderRules: set.GetHeaderRules(),
			HasFile:     set.GetHasFile(),
		}
	}
	return st, nil
}

// liveRelease describes the node's live version, with the note of its
// deploy when that deploy is one of d's.
func (s *Service) liveRelease(ctx context.Context, d *models.Domain, live *agentv1.SiteRelease) (*LiveRelease, error) {
	out := &LiveRelease{ID: live.GetId(), Files: live.GetFiles(), Bytes: live.GetBytes()}
	if live.GetCreatedAt() != nil {
		out.CreatedAt = live.GetCreatedAt().AsTime()
	}
	// A release the panel did not upload has no deploy row and no note.
	if id, perr := uuid.Parse(live.GetId()); perr == nil {
		deploy, err := repo.NewStaticDeployRepo(s.db).FindByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if deploy != nil && deploy.DomainID == d.ID {
			out.Note = deploy.Note
		}
	}
	return out, nil
}

// unlinkedParked lists the parked domains of the account with no target
// that serve d's folder, or the folder d served before its first deploy.
func (s *Service) unlinkedParked(ctx context.Context, account *models.Account, d *models.Domain, site *models.StaticSite) ([]string, error) {
	names := []string{}
	if !eligible(d) {
		return names, nil
	}
	folders := map[string]bool{models.SiteFolder(account.HomeDir, d.DocumentRoot): true}
	if site != nil && site.PreviousDocumentRoot != nil {
		folders[models.SiteFolder(account.HomeDir, *site.PreviousDocumentRoot)] = true
	}
	domains, err := repo.NewDomainRepo(s.db).ListByAccount(ctx, d.AccountID)
	if err != nil {
		return nil, fmt.Errorf("list domains of %s: %w", d.AccountID, err)
	}
	for _, p := range domains {
		if p.Type == models.DomainTypeParked && p.AliasTargetDomainID == nil &&
			folders[models.SiteFolder(account.HomeDir, p.DocumentRoot)] {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// Enable turns static hosting on for d, or sets the client-side routing of
// a site that has it on; an empty spaMode keeps it ("auto" for a new site).
// Turning on changes no document root and sends nothing to the node: the
// first deploy does. A new mode of a site with a live version is pushed,
// the site first and its parked domains after it.
func (s *Service) Enable(ctx context.Context, d *models.Domain, spaMode string) (*Status, error) {
	if spaMode != "" && !validSPAMode(spaMode) {
		return nil, ErrInvalidSPAMode
	}
	if !eligible(d) {
		return nil, ErrNotEligible
	}
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	if !s.available(ctx, account) {
		return nil, ErrNodeUnsupported
	}
	// A concurrent change can turn the feature on or off, or move the
	// folder that was checked; each such pass starts over.
	for range 3 {
		on, err := s.setMode(ctx, d, spaMode)
		if err != nil {
			return nil, err
		}
		if !on {
			on, err = s.turnOn(ctx, account, d, spaMode)
			if err != nil {
				return nil, err
			}
		}
		if current, err := repo.NewDomainRepo(s.db).FindByID(ctx, d.ID); err != nil {
			return nil, err
		} else if current == nil || current.Status == models.DomainStatusDeleted {
			return nil, ErrDomainGone
		} else {
			d = current
		}
		if on {
			return s.Status(ctx, d)
		}
	}
	return nil, fmt.Errorf("turn on static hosting for %s: the domain kept changing", d.Name)
}

// setMode stores mode on a site that is on and reports whether it is on.
func (s *Service) setMode(ctx context.Context, d *models.Domain, mode string) (bool, error) {
	var site *models.StaticSite
	changed := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		row, err := sites.FindForUpdate(ctx, d.ID)
		if err != nil || row == nil {
			return err
		}
		site = row
		if mode == "" || mode == row.SPAMode {
			return nil
		}
		row.SPAMode = mode
		changed = true
		return sites.Upsert(ctx, row)
	})
	if err != nil || site == nil {
		return false, err
	}
	if changed && site.ActiveRelease != nil {
		s.pushMode(ctx, site)
	}
	return true, nil
}

// turnOn inserts the static_sites row of d unless an application lives in
// its document root. The node is asked about wp-config.php before the
// account lock is taken; under the lock the panel's own records are read
// again, and a WordPress row the node was not asked about refuses. An
// install inserts its row under the same lock after checking for this row,
// so the two cannot pass each other. It reports false when d changed
// meanwhile and the caller must look again.
func (s *Service) turnOn(ctx context.Context, account *models.Account, d *models.Domain, mode string) (bool, error) {
	checked, err := s.checkApps(ctx, account, d)
	if err != nil {
		return false, err
	}
	if mode == "" {
		mode = models.StaticSPAModeAuto
	}
	on := false
	err = s.limits.WithAccountLock(ctx, d.AccountID, func(tx *sql.Tx, _ *models.Account) error {
		current, err := repo.NewDomainRepo(tx).FindByIDForUpdate(ctx, d.ID)
		if err != nil {
			return err
		}
		if current == nil || current.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		sites := repo.NewStaticSiteRepo(tx)
		existing, err := sites.Find(ctx, d.ID)
		if err != nil {
			return err
		}
		if existing != nil || current.DocumentRoot != d.DocumentRoot {
			return nil
		}
		if err := refuseApps(ctx, tx, d.ID, checked); err != nil {
			return err
		}
		on = true
		return sites.Upsert(ctx, &models.StaticSite{DomainID: d.ID, SPAMode: mode})
	})
	return on, err
}

// checkApps refuses d when an application lives in its document root, and
// returns the WordPress rows whose wp-config.php the node says is gone.
func (s *Service) checkApps(ctx context.Context, account *models.Account, d *models.Domain) (map[uuid.UUID]bool, error) {
	apps, err := repo.NewInstalledAppRepo(s.db).ListByDomain(ctx, d.ID)
	if err != nil {
		return nil, fmt.Errorf("list applications of %s: %w", d.Name, err)
	}
	dbs, err := repo.NewDatabaseRepo(s.db).ListByDomain(ctx, d.ID)
	if err != nil {
		return nil, fmt.Errorf("list databases of %s: %w", d.Name, err)
	}
	if hasSiteApp(apps) {
		return nil, ErrDomainHasApp
	}
	wordPress := wordPressRows(dbs, apps)
	for _, row := range wordPress {
		if s.now().Sub(row.CreatedAt) < wordPressInstallWindow {
			return nil, ErrDomainHasApp
		}
	}
	if account.NodeID == nil || s.dialFiles == nil {
		return nil, ErrNodeUnavailable
	}
	client, closeClient, err := s.dialFiles(ctx, *account.NodeID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	}
	defer func() {
		if err := closeClient(); err != nil {
			slog.WarnContext(ctx, "static site: close file client", "error", err)
		}
	}()
	files := nodeFiles{client: client, tenant: account.ID.String(), timeout: s.nodeTimeout}
	folder := models.SiteFolder(account.HomeDir, d.DocumentRoot)
	// A WordPress uploaded by hand has no row: look at the top too.
	if err := refuseWordPress(ctx, files, path.Join(folder, "wp-config.php")); err != nil {
		return nil, err
	}
	checked := map[uuid.UUID]bool{}
	for _, row := range wordPress {
		if err := refuseWordPress(ctx, files, path.Join(folder, row.InstallPath, "wp-config.php")); err != nil {
			return nil, err
		}
		checked[row.ID] = true
	}
	return checked, nil
}

func refuseWordPress(ctx context.Context, files nodeFiles, config string) error {
	found, err := files.exists(ctx, config)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	}
	if found {
		return ErrDomainHasApp
	}
	return nil
}

// refuseApps reads, under the account lock, what checkApps read without it.
func refuseApps(ctx context.Context, tx *sql.Tx, domainID uuid.UUID, checked map[uuid.UUID]bool) error {
	apps, err := repo.NewInstalledAppRepo(tx).ListByDomain(ctx, domainID)
	if err != nil {
		return fmt.Errorf("list applications of %s: %w", domainID, err)
	}
	if hasSiteApp(apps) {
		return ErrDomainHasApp
	}
	dbs, err := repo.NewDatabaseRepo(tx).ListByDomain(ctx, domainID)
	if err != nil {
		return fmt.Errorf("list databases of %s: %w", domainID, err)
	}
	for _, row := range wordPressRows(dbs, apps) {
		if !checked[row.ID] {
			return ErrDomainHasApp
		}
	}
	return nil
}

// hasSiteApp reports an application installed on the domain itself, at its
// root or in a sub-path. Applications on its subdomains live elsewhere.
// Every row counts until it is uninstalled, whatever its status: a failed
// install, or one whose node answer was lost, may have left its files in
// the folder a deploy would take over.
func hasSiteApp(apps []models.InstalledApp) bool {
	for _, app := range apps {
		if app.SubdomainID == nil {
			return true
		}
	}
	return false
}

// wordPressRows are the domain's databases no application owns: the
// WordPress installer records each install only as its database.
func wordPressRows(dbs []models.Database, apps []models.InstalledApp) []models.Database {
	owned := map[uuid.UUID]bool{}
	for _, app := range apps {
		if app.DatabaseID != nil {
			owned[*app.DatabaseID] = true
		}
	}
	var out []models.Database
	for _, db := range dbs {
		if !owned[db.ID] {
			out = append(out, db)
		}
	}
	return out
}

// Disable turns static hosting off for d. When a deploy had switched the
// document root, the previous one comes back, byte for byte, on d and on
// the parked domains that followed it, and the node gets the parked
// domains before d: a parked domain may name the site only while the site
// is static. Running deploys end failed with SiteRemovedCode in the same
// transaction. With deleteReleases the node then deletes every version; if
// it does not, the feature is still off and the error is ErrReleasesKept.
func (s *Service) Disable(ctx context.Context, d *models.Domain, deleteReleases bool) error {
	if !eligible(d) {
		return ErrNotEligible
	}
	account, err := s.account(ctx, d)
	if err != nil {
		return err
	}
	if account.Kind == models.KindStatic {
		return ErrStaticAccount
	}
	var off *storedSite // set when the roots were switched
	var restored, kept []uuid.UUID
	var ended []models.StaticDeploy
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		sites := repo.NewStaticSiteRepo(tx)
		site, err := sites.FindForUpdate(ctx, d.ID)
		if err != nil || site == nil {
			return err
		}
		locked, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, d.AccountID)
		if err != nil {
			return fmt.Errorf("lock account of %s: %w", d.Name, err)
		}
		if locked == nil {
			return ErrDomainGone
		}
		domains := repo.NewDomainRepo(tx)
		current, err := domains.FindByIDForUpdate(ctx, d.ID)
		if err != nil {
			return err
		}
		if current == nil || current.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		if site.PreviousDocumentRoot != nil {
			previous := *site.PreviousDocumentRoot
			if restored, err = moveRoots(ctx, domains, locked.HomeDir, current, previous); err != nil {
				return err
			}
			off = &storedSite{roots: slices.Repeat([]string{previous}, len(restored)+1)}
		}
		deploys := repo.NewStaticDeployRepo(tx)
		if ended, err = deploys.FailRunning(ctx, d.ID, SiteRemovedCode, "Static hosting was turned off."); err != nil {
			return err
		}
		// The live version stays on the node and can be made live again
		// after the site is turned back on.
		if kept, err = deploys.KeepActive(ctx, d.ID); err != nil {
			return err
		}
		return sites.Delete(ctx, d.ID)
	})
	if err != nil {
		return err
	}
	if off != nil {
		_ = s.pushParkedFirst(ctx, d.ID, restored, false) // logged there
		s.pushIfReplaced(ctx, d.ID, restored, off.same)
	}
	for _, dep := range ended {
		// One never finished is not reported when it ends anywhere else.
		if dep.FinishSeq != nil {
			s.emitDeployEnd(ctx, &dep)
		}
	}
	if !deleteReleases {
		return nil
	}
	if err := s.removeSite(ctx, account, d); err != nil {
		slog.WarnContext(ctx, "static site: versions not deleted", "domain", d.Name, "error", err)
		return fmt.Errorf("%w: %w", ErrReleasesKept, err)
	}
	// Only the versions that existed when the site was turned off: a
	// deploy made since is not among them.
	return repo.NewStaticDeployRepo(s.db).MarkRemoved(ctx, d.ID, kept)
}

// moveRoots gives site and the parked domains that follow it from the
// site's folder the document root root, in the order that keeps them
// linked: the parked domains first, then the site. It returns the parked
// domains.
func moveRoots(ctx context.Context, domains *repo.DomainRepo, home string, site *models.Domain, root string) ([]uuid.UUID, error) {
	parked, err := domains.ListParkedOn(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	folder := models.SiteFolder(home, site.DocumentRoot)
	var moved []uuid.UUID
	for _, p := range parked {
		if models.SiteFolder(home, p.DocumentRoot) != folder {
			continue
		}
		if err := domains.SetAliasTarget(ctx, p.ID, &site.ID, root); err != nil {
			return nil, fmt.Errorf("move the root of %s: %w", p.Name, err)
		}
		moved = append(moved, p.ID)
	}
	if err := domains.SetDocumentRoot(ctx, site.ID, root); err != nil {
		return nil, fmt.Errorf("move the root of %s: %w", site.Name, err)
	}
	return moved, nil
}

// pushMode sends the new mode of a live site, the site first, in one
// background batch. A failed push is repaired like any background push; the
// stored change stands.
func (s *Service) pushMode(ctx context.Context, site *models.StaticSite) {
	ctx = context.WithoutCancel(ctx)
	ids := s.siteFirst(ctx, site.DomainID, nil)
	pushCtx, run := service.OrderedAgentPushes(ctx)
	_ = s.emitUpdates(pushCtx, ids, false) // logged there
	service.AfterOrderedPushes(pushCtx, func() {
		s.pushIfReplaced(ctx, site.DomainID, ids[1:], unchangedSince(site.UpdatedAt))
	})
	run()
}

// siteFirst is the order for a site that stays static: the site, the parked
// domains that follow it, and those of parked that do not any more.
func (s *Service) siteFirst(ctx context.Context, siteID uuid.UUID, parked []uuid.UUID) []uuid.UUID {
	following, err := repo.NewDomainRepo(s.db).ListParkedOn(ctx, siteID)
	if err != nil {
		slog.ErrorContext(ctx, "static site: list parked domains to push", "domain_id", siteID, "error", err)
	}
	ids := []uuid.UUID{siteID}
	for _, p := range following {
		ids = append(ids, p.ID)
	}
	for _, id := range parked {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// pushParkedFirst sends the parked domains that stopped naming the site,
// then the site that stopped being static, and waits for the node, so the
// versions can be deleted, or the next one deployed, after it.
func (s *Service) pushParkedFirst(ctx context.Context, siteID uuid.UUID, parked []uuid.UUID, again bool) error {
	return s.pushAwaited(ctx, siteID, append(slices.Clone(parked), siteID), again)
}

// pushAwaited sends the domains of a site in order and waits for the node.
// The stored change stands whatever the error. A push that did not arrive
// schedules the account repair; one the node refused does not.
func (s *Service) pushAwaited(ctx context.Context, siteID uuid.UUID, ids []uuid.UUID, again bool) error {
	pushCtx, result := service.AwaitedAgentPushes(context.WithoutCancel(ctx))
	err := s.emitUpdates(pushCtx, ids, again)
	if err = errors.Join(err, result()); err != nil {
		slog.WarnContext(ctx, "static site: push of the stored roots failed", "domain_id", siteID, "error", err)
	}
	return err
}

// emitUpdates pushes each domain as it is stored now, in order. The error
// names those that could not be read and were not pushed. With again nothing
// changed since the last push, and the customer's webhooks are not told.
func (s *Service) emitUpdates(ctx context.Context, ids []uuid.UUID, again bool) error {
	if s.events == nil {
		return nil
	}
	var failures []error
	domains := repo.NewDomainRepo(s.db)
	for _, id := range ids {
		d, err := domains.FindByID(ctx, id)
		if err != nil || d == nil || d.Status == models.DomainStatusDeleted {
			if err != nil {
				slog.ErrorContext(ctx, "static site: load domain to push", "domain_id", id, "error", err)
				failures = append(failures, fmt.Errorf("load domain %s to push: %w", id, err))
			}
			continue
		}
		if d.Type == models.DomainTypeParked {
			account, err := s.account(ctx, d)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if account.Kind == models.KindStatic {
				continue
			}
		}
		s.events.Emit(ctx, service.Event{Type: service.EventDomainUpdated, AccountID: d.AccountID, Domain: d, Replay: again})
	}
	return errors.Join(failures...)
}

// emitDeployEnd tells customer webhooks how a finished deploy ended.
func (s *Service) emitDeployEnd(ctx context.Context, dep *models.StaticDeploy) {
	if s.events == nil {
		return
	}
	eventType := service.EventStaticSiteDeployFailed
	if dep.State == models.StaticDeployActive {
		eventType = service.EventStaticSiteDeployed
	}
	s.events.Emit(context.WithoutCancel(ctx), service.Event{Type: eventType, AccountID: dep.AccountID, StaticDeploy: dep})
}

func (s *Service) removeSite(ctx context.Context, account *models.Account, d *models.Domain) error {
	return s.onNode(ctx, nodeOf(account), removeTimeout, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		// The site may have been turned on again since it was turned off;
		// its versions are its own again then. Asked as late as possible.
		on, err := s.IsOn(ctx, d.ID)
		if err != nil {
			return err
		}
		if on {
			return errSiteOnAgain
		}
		_, err = client.RemoveSite(ctx, &agentv1.RemoveSiteRequest{TenantId: account.ID.String(), Domain: d.Name})
		return err
	})
}

// readSite asks the node what it serves for domain, within nodeTimeout.
func (s *Service) readSite(ctx context.Context, node uuid.UUID, tenant, domain string) (*agentv1.GetSiteResponse, error) {
	var resp *agentv1.GetSiteResponse
	err := s.onNode(ctx, node, s.nodeTimeout, func(ctx context.Context, client agentv1.SiteServiceClient) (err error) {
		resp, err = client.GetSite(ctx, &agentv1.GetSiteRequest{TenantId: tenant, Domain: domain})
		return err
	})
	return resp, err
}

// onNode runs fn with the SiteService of node and at most limit of time.
func (s *Service) onNode(ctx context.Context, node uuid.UUID, limit time.Duration, fn func(context.Context, agentv1.SiteServiceClient) error) error {
	if node == uuid.Nil || s.dialSites == nil {
		return ErrNodeUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	client, closeClient, err := s.dialSites(ctx, node)
	if err != nil {
		return err
	}
	defer closeQuietly(ctx, closeClient)
	return fn(ctx, client)
}

// available reports whether the account's node reported the capability on
// a fresh heartbeat. Any doubt reads as no.
func (s *Service) available(ctx context.Context, account *models.Account) bool {
	return nodeServesStaticSites(ctx, s.db, account, s.now(), s.staleAfter)
}

func (s *Service) account(ctx context.Context, d *models.Domain) (*models.Account, error) {
	account, err := repo.NewAccountRepo(s.db).FindByID(ctx, d.AccountID)
	if err != nil {
		return nil, fmt.Errorf("load account of %s: %w", d.Name, err)
	}
	if account == nil {
		return nil, fmt.Errorf("account of %s: %w", d.Name, sql.ErrNoRows)
	}
	return account, nil
}

func nodeOf(account *models.Account) uuid.UUID {
	if account.NodeID == nil {
		return uuid.Nil
	}
	return *account.NodeID
}

func (s *Service) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "static site: roll back", "error", err)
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

// nodeFiles answers whether a file exists in a tenant's home. The node's
// Browse fails alike for a folder that does not exist and for one it cannot
// read, so a folder that fails to list counts as missing only when its
// parent lists without it.
type nodeFiles struct {
	client  agentv1.FileServiceClient
	tenant  string
	timeout time.Duration
}

// exists reports whether file, relative to the home, is there and is not a
// directory.
func (n nodeFiles) exists(ctx context.Context, file string) (bool, error) {
	return n.entry(ctx, strings.Trim(path.Clean("/"+file), "/"), false)
}

// entry reports whether p is in its folder, as a directory when dir is set
// and as anything else otherwise.
func (n nodeFiles) entry(ctx context.Context, p string, dir bool) (bool, error) {
	if p == "" {
		return true, nil // the home
	}
	parent, name := path.Split(p)
	parent = strings.TrimSuffix(parent, "/")
	entries, err := n.browse(ctx, parent)
	if err == nil {
		for _, e := range entries {
			if e.GetName() == name && e.GetIsDir() == dir {
				return true, nil
			}
		}
		return false, nil
	}
	if parent == "" {
		return false, err
	}
	present, perr := n.entry(ctx, parent, true)
	if perr != nil {
		return false, perr
	}
	if !present {
		return false, nil
	}
	return false, err
}

func (n nodeFiles) browse(ctx context.Context, dir string) ([]*agentv1.FileEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	resp, err := n.client.Browse(ctx, &agentv1.BrowseRequest{TenantId: n.tenant, Path: dir})
	if err != nil {
		return nil, fmt.Errorf("browse %q: %w", dir, err)
	}
	return resp.GetEntries(), nil
}
