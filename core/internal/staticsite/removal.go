package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// firstRemovalDelay gives the node time to apply the removal of the
	// domain before its folder is asked for.
	firstRemovalDelay = 15 * time.Second
	// defaultFolderTime bounds each of the two calls that delete a folder.
	// The account stays locked meanwhile.
	defaultFolderTime = 30 * time.Second
	// defaultFolderMargin is how long after its limit, or after it was
	// cancelled, a deletion whose answer was lost may still be at work.
	defaultFolderMargin = 2 * time.Second
)

// removalDelays are the waits after each failed attempt; the last one
// repeats until the folder is gone.
var removalDelays = []time.Duration{15 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// errDomainOnNode: the node has not applied the removal of the domain.
var errDomainOnNode = errors.New("the node still has the domain")

// SiteFolderFate is what happens to the folder sites/<domain> of a removed
// domain.
type SiteFolderFate string

const (
	// SiteFolderNone: the domain never had a version.
	SiteFolderNone SiteFolderFate = "none"
	// SiteFolderScheduled: the node deletes it once it dropped the domain.
	SiteFolderScheduled SiteFolderFate = "scheduled"
	// SiteFolderShared: another site serves files of it, so it stays.
	SiteFolderShared SiteFolderFate = "shared"
	// SiteFolderKept: it stays because the caller asked, or because the
	// folder from before the first deploy, which is never deleted, overlaps
	// it.
	SiteFolderKept SiteFolderFate = "kept"
)

// RemovedDomain is what RemoveDomain leaves to do after its transaction.
type RemovedDomain struct {
	// Switched is set when the document root was the site's current link.
	// Only Folder says then what happens to the files.
	Switched bool
	Folder   SiteFolderFate
	parked   []uuid.UUID
	ended    []models.StaticDeploy
}

// folderRemoval says how the folders of removed domains are deleted.
type folderRemoval struct {
	// limit bounds each call; margin is added when its answer was lost.
	limit, margin time.Duration
	// repair sends the state of an account again.
	repair func(accountID uuid.UUID)
}

// WithRepair has fn send the state of an account again when its node still
// has a domain the panel removed.
func (s *Service) WithRepair(fn func(accountID uuid.UUID)) *Service {
	s.folders.repair = fn
	return s
}

// LockSite locks the static site of domainID, if it has one, for a
// transaction that goes on to lock the domain row.
func LockSite(ctx context.Context, tx *sql.Tx, domainID uuid.UUID) error {
	_, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, domainID)
	return err
}

// RemoveDomain takes the static site off d in the transaction that removes
// d: its deploys end, and the deletion of its folder is queued unless
// keepFiles is set or the folder has to stay. The caller ran LockSite, holds
// the domain row, has not removed the domain yet, and calls DomainRemoved
// after the commit.
func (s *Service) RemoveDomain(ctx context.Context, tx *sql.Tx, d *models.Domain, keepFiles bool) (*RemovedDomain, error) {
	out := &RemovedDomain{Folder: SiteFolderNone}
	sites, deploys, removals := repo.NewStaticSiteRepo(tx), repo.NewStaticDeployRepo(tx), repo.NewStaticSiteRemovalRepo(tx)
	// Read again: the site may have been turned on before the domain row was
	// locked.
	site, err := sites.FindForUpdate(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	had, err := removals.HadVersions(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	account, err := repo.NewAccountRepo(tx).FindByID(ctx, d.AccountID)
	if err != nil {
		return nil, fmt.Errorf("load account of %s: %w", d.Name, err)
	}
	if account == nil {
		return nil, ErrDomainGone
	}
	if site != nil && account.Kind == models.KindStatic {
		out.Switched = true
		domains := repo.NewDomainRepo(tx)
		aliases, err := domains.ListParkedOn(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		for _, alias := range aliases {
			if alias.AccountID != account.ID {
				return nil, ErrDomainGone
			}
			if err := domains.Delete(ctx, alias.ID); err != nil {
				return nil, err
			}
		}
	} else if site != nil && site.PreviousDocumentRoot != nil {
		out.Switched = models.SiteFolder(account.HomeDir, d.DocumentRoot) == models.StaticDocumentRoot(d.Name)
		parked, err := repo.NewDomainRepo(tx).ListParkedOn(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range parked {
			out.parked = append(out.parked, p.ID)
		}
	}
	if out.ended, err = deploys.FailRunning(ctx, d.ID, SiteRemovedCode, "The domain was removed."); err != nil {
		return nil, err
	}
	if _, err := deploys.KeepActive(ctx, d.ID); err != nil {
		return nil, err
	}
	if err := sites.Delete(ctx, d.ID); err != nil {
		return nil, err
	}
	if !had {
		return out, nil
	}
	if out.Folder, err = s.folderFate(ctx, tx, account, d, site, keepFiles); err != nil {
		return nil, err
	}
	if out.Folder == SiteFolderScheduled {
		if err := removals.Add(ctx, d.ID, firstRemovalDelay); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) folderFate(ctx context.Context, tx *sql.Tx, account *models.Account, d *models.Domain, site *models.StaticSite, keepFiles bool) (SiteFolderFate, error) {
	folder, ok := siteFolder(d.Name)
	if keepFiles || !ok {
		return SiteFolderKept, nil
	}
	previous := d.DocumentRoot
	if site != nil && site.PreviousDocumentRoot != nil {
		previous = *site.PreviousDocumentRoot
	}
	if account.Kind != models.KindStatic && overlaps(account.HomeDir, previous, folder) {
		return SiteFolderKept, nil
	}
	used, err := folderInUse(ctx, tx, account, folder, d.ID)
	if err != nil {
		return "", err
	}
	if used {
		return SiteFolderShared, nil
	}
	return SiteFolderScheduled, nil
}

// DomainRemoved queues on ctx the pushes of the parked domains that stopped
// following the removed site. The node may serve them from the site as long
// as it has them as they were, so they go before the domain's own removal.
func (s *Service) DomainRemoved(ctx context.Context, removed *RemovedDomain) {
	_ = s.emitUpdates(ctx, removed.parked, false) // logged there
	for _, dep := range removed.ended {
		// One never finished is not reported when it ends anywhere else.
		if dep.FinishSeq != nil {
			s.emitDeployEnd(ctx, &dep)
		}
	}
}

// siteFolder is the folder of the domain's versions, and false for a name
// that is not one folder.
func siteFolder(domain string) (string, bool) {
	folder := path.Dir(models.StaticDocumentRoot(domain))
	return folder, domain != "" && folder == "sites/"+domain && strings.Count(folder, "/") == 1
}

// folderInUse reports whether a live domain of the account, other than
// except, or a subdomain serves files of folder, or did before its first
// deploy.
func folderInUse(ctx context.Context, tx *sql.Tx, account *models.Account, folder string, except uuid.UUID) (bool, error) {
	domains, err := repo.NewDomainRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return false, fmt.Errorf("list the domains of %s: %w", account.ID, err)
	}
	subs, err := repo.NewSubdomainRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return false, fmt.Errorf("list the subdomains of %s: %w", account.ID, err)
	}
	var roots []string
	for _, d := range domains {
		if d.ID != except {
			roots = append(roots, d.DocumentRoot)
		}
	}
	for _, sub := range subs {
		roots = append(roots, sub.DocumentRoot)
	}
	static, err := repo.NewStaticSiteRepo(tx).AccountFolders(ctx, account.ID, except)
	if err != nil {
		return false, err
	}
	for _, root := range append(roots, static...) {
		if overlaps(account.HomeDir, root, folder) {
			return true, nil
		}
	}
	return false, nil
}

// overlaps reports whether root, a document root as stored, is folder, lies
// in it or holds it. A root that cannot be placed inside the home counts as
// overlapping, so an unexpected layout keeps the files.
func overlaps(home, root, folder string) bool {
	root = models.SiteFolder(home, root)
	if root == "" || path.IsAbs(root) || path.Clean(root) != root || root == "." || root == ".." || strings.HasPrefix(root, "../") {
		return true
	}
	return root == folder || strings.HasPrefix(root, folder+"/") || strings.HasPrefix(folder, root+"/")
}

// RemoveFolders deletes the queued folders that are due, one at a time. One
// that fails is tried again later, until the node deleted it.
func (s *Service) RemoveFolders(ctx context.Context) error {
	var failures []error
	for ctx.Err() == nil {
		item, err := s.removeNextFolder(ctx)
		if err != nil {
			failures = append(failures, err)
		}
		if item == nil {
			break
		}
		if err == nil {
			continue
		}
		if errors.Is(err, errDomainOnNode) && s.folders.repair != nil {
			s.folders.repair(item.AccountID)
		}
		delay := removalDelays[min(item.Attempts, len(removalDelays)-1)]
		if err := s.postponeRemoval(ctx, item.DomainID, delay, err); err != nil {
			// It is still due; leave it to the next pass.
			return errors.Join(append(failures, err)...)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) postponeRemoval(ctx context.Context, domainID uuid.UUID, delay time.Duration, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer cancel()
	return repo.NewStaticSiteRemovalRepo(s.db).Postpone(ctx, domainID, delay, cleanText(cause.Error(), maxErrorMessageBytes))
}

// removeNextFolder works on the folder that is due longest and returns it,
// or nil when none is due. Its transaction holds the account row from the
// checks until the node can no longer be at work: whoever adds a domain or
// moves a document root takes the same lock, so the folder cannot get a new
// owner in between. The transaction outlives ctx for that reason.
func (s *Service) removeNextFolder(ctx context.Context) (item *repo.StaticSiteRemoval, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	tx, err := s.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "static site: roll back", "error", err)
		}
	}()
	if item, err = repo.NewStaticSiteRemovalRepo(tx).LockDue(ctx); err != nil || item == nil {
		return nil, err
	}
	if err := s.removeFolder(ctx, tx, *item); err != nil {
		return item, fmt.Errorf("delete the static site folder of %s: %w", item.Domain, err)
	}
	if err := tx.Commit(); err != nil {
		return item, fmt.Errorf("commit transaction: %w", err)
	}
	return item, nil
}

// removeFolder deletes the folder of item, or decides that it stays, and
// takes it off the queue.
func (s *Service) removeFolder(ctx context.Context, tx *sql.Tx, item repo.StaticSiteRemoval) error {
	removals := repo.NewStaticSiteRemovalRepo(tx)
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, item.AccountID)
	if err != nil {
		return fmt.Errorf("lock account: %w", err)
	}
	if account == nil || account.Status == models.StatusDeleted {
		return removals.Delete(ctx, item.DomainID) // the home goes with the account
	}
	if account.EffectiveStatus() != models.StatusActive {
		return ErrAccountSuspended
	}
	folder, ok := siteFolder(item.Domain)
	stays := !ok
	if !stays {
		if stays, err = removals.ReplacedSince(ctx, item.DomainID); err != nil {
			return err
		}
	}
	if !stays {
		if stays, err = folderInUse(ctx, tx, account, folder, item.DomainID); err != nil {
			return err
		}
	}
	if stays {
		slog.InfoContext(ctx, "static site: the folder of a removed domain stays, as it is in use again",
			"domain", item.Domain, "account_id", item.AccountID)
		return removals.Delete(ctx, item.DomainID)
	}
	deploys := repo.NewStaticDeployRepo(tx)
	busy, err := deploys.SiteBusy(ctx, item.DomainID)
	if err != nil {
		return err
	}
	if busy {
		return errors.New("a deploy of the site is still at work")
	}
	if err := s.deleteFolder(ctx, account, item.Domain, folder); err != nil {
		return err
	}
	// The node has done it: a caller that goes away does not undo that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTime)
	defer cancel()
	kept, err := deploys.KeepActive(ctx, item.DomainID)
	if err != nil {
		return err
	}
	if err := deploys.MarkRemoved(ctx, item.DomainID, kept); err != nil {
		return err
	}
	return removals.Delete(ctx, item.DomainID)
}

// deleteFolder has the node delete folder. RemoveSite is asked first, for
// its answer: it knows no site of a domain the node dropped, and only then
// nothing on the node serves the folder or works in it.
func (s *Service) deleteFolder(ctx context.Context, account *models.Account, domain, folder string) error {
	node, tenant := nodeOf(account), account.ID.String()
	err := s.onNode(ctx, node, s.folders.limit, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		_, err := client.RemoveSite(ctx, &agentv1.RemoveSiteRequest{TenantId: tenant, Domain: domain})
		return err
	})
	switch status.Code(err) {
	case codes.NotFound:
	case codes.OK, codes.FailedPrecondition:
		return errDomainOnNode
	default:
		return fmt.Errorf("ask whether the domain is gone: %w", err)
	}
	if s.dialFiles == nil {
		return ErrNodeUnavailable
	}
	client, closeClient, err := s.dialFiles(ctx, node)
	if err != nil {
		return err
	}
	defer closeQuietly(ctx, closeClient)
	files := nodeFiles{client: client, tenant: tenant, timeout: s.nodeTimeout}
	parent := path.Dir(folder)
	real, err := files.entry(ctx, parent, true)
	if err != nil {
		return err
	}
	if !real {
		// Missing, or a link of the customer's: what it leads to is not
		// the panel's to delete.
		slog.InfoContext(ctx, "static site: no folder to delete for a removed domain", "domain", domain, "account_id", account.ID)
		return nil
	}
	return s.deletePath(ctx, client, tenant, folder)
}

// deletePath has the node delete p. When the answer is lost it returns only
// after the node gave up too: the node has the same limit as the call.
func (s *Service) deletePath(ctx context.Context, client agentv1.FileServiceClient, tenant, p string) error {
	callCtx, cancel := context.WithTimeout(ctx, s.folders.limit)
	defer cancel()
	resp, err := client.Delete(callCtx, &agentv1.DeleteRequest{TenantId: tenant, Path: p})
	switch status.Code(err) {
	case codes.OK:
		if !resp.GetSuccess() {
			return errors.New("the node did not confirm the deletion")
		}
		return nil
	case codes.DeadlineExceeded, codes.Unavailable, codes.Canceled:
		// Nothing to wait for but the end of the call itself; ctx ending
		// cancels it on the node as well.
		<-callCtx.Done()
		time.Sleep(s.folders.margin)
	}
	return fmt.Errorf("delete %s: %w", p, err)
}
