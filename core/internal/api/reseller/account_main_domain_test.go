package reseller_test

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Changing an account's main domain follows the name rules of creating one,
// and a name stored before those rules never blocks other edits.
func TestResellerUpdateAccountValidatesMainDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	resellerID := seedReseller(t, db)
	accountID := seedAccount(t, db, resellerID)
	token := makeToken(t, resellerID, models.RoleReseller)
	update := func(name string) (int, string, string) {
		t.Helper()
		rec := serve(t, router, "PUT", "/accounts/"+accountID.String(), token, map[string]any{"main_domain": name})
		account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
		require.NoError(t, err)
		return rec.Code, errorCode(rec.Body.Bytes()), account.MainDomain
	}

	before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	for name, code := range map[string]string{"not a name;": "invalid_domain_name", "localhost": "reserved_domain_name"} {
		status, got, stored := update(name)
		require.Equal(t, http.StatusUnprocessableEntity, status, name)
		require.Equal(t, code, got)
		require.Equal(t, before.MainDomain, stored)
	}

	domain := func(id uuid.UUID) string {
		d := &models.Domain{AccountID: id, Name: uuid.NewString() + ".example.com", Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
		require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), d))
		t.Cleanup(func() { _, err := db.Exec("DELETE FROM domains WHERE id=$1", d.ID); require.NoError(t, err) })
		return d.Name
	}
	foreign := domain(seedAccount(t, db, resellerID))
	for _, candidate := range []string{foreign, "www." + foreign} {
		status, _, stored := update(candidate)
		require.Equal(t, http.StatusConflict, status)
		require.Equal(t, before.MainDomain, stored)
	}

	status, got, stored := update(domainnametest.OfLength("long-"+uuid.NewString()[:8], 235))
	require.Equal(t, http.StatusUnprocessableEntity, status)
	require.Equal(t, "domain_name_too_long", got)
	require.Equal(t, before.MainDomain, stored)

	own := domain(accountID)
	status, _, stored = update(own)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, own, stored)

	name := uuid.NewString()[:8] + ".example.com"
	status, _, stored = update("NEW-" + name + ".")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "new-"+name, stored)

	_, err = db.Exec(`UPDATE accounts SET main_domain='legacy name' WHERE id=$1`, accountID)
	require.NoError(t, err)
	status, _, _ = update("legacy name")
	require.Equal(t, http.StatusOK, status)
}

func TestResellerUpdateAccountConcurrentDomainClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	reseller := seedReseller(t, db)
	account := seedAccount(t, db, reseller)
	other := seedAccount(t, db, reseller)
	token := makeToken(t, reseller, models.RoleReseller)
	before, err := repo.NewAccountRepo(db).FindByID(t.Context(), account)
	require.NoError(t, err)

	for _, prefix := range []string{"", "www."} {
		t.Run("claim-"+prefix, func(t *testing.T) {
			ctx := t.Context()
			// Preflight cannot see the other account's uncommitted domain.
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			t.Cleanup(func() {
				if err := tx.Rollback(); !errors.Is(err, sql.ErrTxDone) {
					require.NoError(t, err)
				}
			})
			d := &models.Domain{AccountID: other, Name: uuid.NewString() + ".example.com", Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
			require.NoError(t, repo.NewDomainRepo(tx).Create(ctx, d))
			var pid int
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
			body := strings.NewReader(`{"main_domain":"` + prefix + d.Name + `","status":"suspended"}`)
			req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/accounts/"+account.String(), body)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				router.ServeHTTP(rec, req)
			}()
			require.Eventually(t, func() bool {
				select {
				case <-done:
					return true
				default:
				}
				var blocked bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit())
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("account update did not finish")
			}
			require.Equal(t, http.StatusConflict, rec.Code)
			want := "domain_already_exists"
			if prefix != "" {
				want = "domain_owned_by_another_account"
			}
			require.Equal(t, want, errorCode(rec.Body.Bytes()))
			after, err := repo.NewAccountRepo(db).FindByID(ctx, account)
			require.NoError(t, err)
			require.Equal(t, before.MainDomain, after.MainDomain)
			require.Equal(t, before.Status, after.Status)
		})
	}
}
