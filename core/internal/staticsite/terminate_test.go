package staticsite_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Deleting an account takes its locks in the order the static sites do.
func TestTerminateAccountDoesNotDeadlockWithASwitch(t *testing.T) {
	for _, through := range []string{"the service", "the repository"} {
		t.Run(through, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			tx, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			_, err = repo.NewStaticSiteRepo(tx).FindForUpdate(t.Context(), site.ID)
			require.NoError(t, err)
			done := make(chan error, 1)
			ctx := context.WithoutCancel(t.Context())
			go func() {
				if through == "the service" {
					done <- service.NewAccountService(f.db, nil, nil).TerminateAccount(ctx, f.account.ID)
					return
				}
				done <- repo.NewAccountRepo(f.db).HardDelete(ctx, f.account.ID)
			}()
			time.Sleep(300 * time.Millisecond) // it waits for the site by now
			account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(t.Context(), f.account.ID)
			assert.NoError(t, err)
			assert.NotNil(t, account)
			_ = tx.Commit()
			require.NoError(t, <-done)
		})
	}
}
