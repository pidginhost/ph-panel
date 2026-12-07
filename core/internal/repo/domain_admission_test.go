package repo_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainWritesSerializeAdmission(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	other, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	for _, kind := range []string{"domain then subdomain", "subdomain then domain", "parent then child", "child then parent"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			name := "race-" + uuid.NewString()[:8] + ".example"
			parent := &models.Domain{AccountID: owner, Name: name, Type: models.DomainTypeAddon, Status: models.StatusActive}
			if kind == "domain then subdomain" || kind == "subdomain then domain" {
				require.NoError(t, repo.NewDomainRepo(db).Create(ctx, parent))
			}
			first, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = first.Rollback() })
			second, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = second.Rollback() })
			var pid int
			require.NoError(t, second.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			sub := &models.Subdomain{AccountID: owner, DomainID: parent.ID, Prefix: "www", Status: models.StatusActive}
			child := &models.Domain{AccountID: owner, Name: "www." + name, Type: models.DomainTypeAddon, Status: models.StatusActive}
			var next func() error
			switch kind {
			case "domain then subdomain":
				require.NoError(t, repo.NewDomainRepo(first).Create(ctx, child))
				next = func() error { return repo.NewSubdomainRepo(second).Create(ctx, sub) }
			case "subdomain then domain":
				require.NoError(t, repo.NewSubdomainRepo(first).Create(ctx, sub))
				next = func() error { return repo.NewDomainRepo(second).Create(ctx, child) }
			case "parent then child":
				require.NoError(t, repo.NewDomainRepo(first).Create(ctx, parent))
				child.AccountID = other
				next = func() error { return repo.NewDomainRepo(second).Create(ctx, child) }
			case "child then parent":
				require.NoError(t, repo.NewDomainRepo(first).Create(ctx, child))
				parent.AccountID = other
				next = func() error { return repo.NewDomainRepo(second).Create(ctx, parent) }
			}
			var finished atomic.Bool
			done := make(chan error, 1)
			go func() {
				done <- next()
				finished.Store(true)
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock')`, pid).Scan(&waiting)
				return err == nil && (waiting || finished.Load())
			}, 5*time.Second, 10*time.Millisecond)
			assert.False(t, finished.Load(), "the second writer must wait for the uncommitted claim")
			require.NoError(t, first.Commit())
			select {
			case err := <-done:
				want := domainname.ErrTaken
				if kind == "parent then child" || kind == "child then parent" {
					want = domainname.ErrForeignOwner
				}
				require.ErrorIs(t, err, want, "the second writer must recheck after the first commits")
			case <-time.After(5 * time.Second):
				t.Fatal("second writer did not finish")
			}
		})
	}
}

func TestDomainAdmissionLegacyWhitespace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	other, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	domains := repo.NewDomainRepo(db)
	for _, whitespace := range []string{"\t", "\r\n", "\v\f", "\u00a0\u3000"} {
		t.Run(whitespace, func(t *testing.T) {
			parent := "legacy-" + uuid.NewString()[:8] + ".example"
			name := "shop." + parent
			var id uuid.UUID
			require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO domains (account_id, name, type, status, document_root)
				VALUES ($1, $2, 'addon', 'active', 'public_html') RETURNING id`, owner, whitespace+name+"."+whitespace).Scan(&id))
			found, err := domains.FindActiveByName(t.Context(), name)
			require.NoError(t, err)
			require.NotNil(t, found, "legacy whitespace must not hide an existing claim")
			require.Equal(t, id, found.ID)
			require.ErrorIs(t, domains.CheckNameAvailable(t.Context(), other, name), domainname.ErrTaken)
			sub := &models.Subdomain{AccountID: owner, DomainID: id, Prefix: "blog", Status: models.StatusActive}
			require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))
			require.ErrorIs(t, domains.CheckNameAvailable(t.Context(), owner, "blog."+name), domainname.ErrTaken,
				"subdomain lookups must trim the legacy parent before forming the FQDN")
			for _, candidate := range []string{"www." + name, parent} {
				require.ErrorIs(t, domains.CheckNameAvailable(t.Context(), other, candidate), domainname.ErrForeignOwner)
				require.ErrorIs(t, domains.Create(t.Context(), &models.Domain{
					AccountID: other, Name: candidate, Type: models.DomainTypeAddon, Status: models.StatusActive,
				}), domainname.ErrForeignOwner, "the write must enforce the same ownership rule")
			}
		})
	}
}
