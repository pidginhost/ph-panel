package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// AccountRestored makes the panel follow the static sites of accountID after
// its whole home was restored from a backup: the live version is the one of
// the time of the backup. A site the backup has no version of gets its
// document root from before the first deploy back, and stays turned on. Run
// it while the account is still suspended. A site whose node gives no answer
// stays as it is stored, and the error names it.
func (s *Service) AccountRestored(ctx context.Context, accountID uuid.UUID) error {
	domains, err := repo.NewDomainRepo(s.db).ListByAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list the domains of %s: %w", accountID, err)
	}
	var failures []error
	for i := range domains {
		if err := s.siteRestored(ctx, &domains[i]); err != nil {
			failures = append(failures, fmt.Errorf("static site of %s: %w", domains[i].Name, err))
		}
	}
	return errors.Join(failures...)
}

func (s *Service) siteRestored(ctx context.Context, d *models.Domain) error {
	before, err := repo.NewStaticSiteRepo(s.db).Find(ctx, d.ID)
	if err != nil || before == nil || before.ActiveRelease == nil {
		return err
	}
	releases, err := s.Sync(ctx, d)
	if err != nil {
		return err
	}
	live := false
	for _, r := range releases {
		live = live || r.Live
	}
	if len(releases) > 0 {
		if !live {
			slog.WarnContext(ctx, "static site: no version is live after a restore", "domain", d.Name)
		}
		return nil
	}
	var back *takenBack
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
		if err != nil {
			return err
		}
		if site == nil || !site.UpdatedAt.Equal(before.UpdatedAt) {
			return fmt.Errorf("the site changed while its versions were read")
		}
		// What the node confirmed was before the restore.
		site.Confirmed = false
		back, err = takeBack(ctx, tx, site, *before.ActiveRelease)
		return err
	}); err != nil {
		return err
	}
	s.pushTakenBack(ctx, back)
	return nil
}
