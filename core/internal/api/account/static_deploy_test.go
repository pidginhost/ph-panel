package account_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func staticDeploysPath(id uuid.UUID) string { return staticSitePath(id) + "/deploys" }

// turnOn turns static hosting on for the fixture's site.
func (f *staticSiteFixture) turnOn(t *testing.T) {
	t.Helper()
	rec := f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func (f *staticSiteFixture) openDeploy(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodPost, staticDeploysPath(f.site.ID), body)
}

func requireDeployError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"`+code+`"}`, rec.Body.String())
}

// Opening a deploy answers the ticket once, with where to send the archive,
// until when, and the limits; the panel keeps only the ticket's hash.
func TestStaticDeployOpen(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	before := time.Now()

	rec := f.openDeploy(t, `{"note":"release 7"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var env struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	keys := []string{}
	for k := range env.Data {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"id", "ticket", "upload_url", "expires_at", "limits"}, keys)
	var opened struct {
		ID        uuid.UUID         `json:"id"`
		Ticket    string            `json:"ticket"`
		UploadURL string            `json:"upload_url"`
		ExpiresAt time.Time         `json:"expires_at"`
		Limits    staticsite.Limits `json:"limits"`
	}
	decodeData(t, rec.Body.Bytes(), &opened)
	assert.True(t, strings.HasPrefix(opened.Ticket, "phsd_"), opened.Ticket)
	assert.Equal(t, "/api/static-deploys/"+opened.ID.String(), opened.UploadURL)
	assert.WithinDuration(t, before.Add(time.Hour), opened.ExpiresAt, time.Minute)
	assert.Equal(t, staticsite.DefaultLimits(), opened.Limits)

	d, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), opened.ID)
	require.NoError(t, err)
	require.NotNil(t, d)
	sum := sha256.Sum256([]byte(opened.Ticket))
	assert.Equal(t, sum[:], []byte(d.TicketHash))
	assert.Equal(t, models.StaticDeployPending, d.State)
	assert.Equal(t, f.site.ID, d.DomainID)
	assert.Equal(t, models.StaticDeploySourceSession, d.Source)
	require.NotNil(t, d.CreatedBy)
	assert.Nil(t, d.APITokenID)
	assert.Equal(t, "release 7", d.Note)

	// The account reads the same state the ticket does.
	rec = f.do(t, http.MethodGet, staticDeploysPath(f.site.ID)+"/"+opened.ID.String(), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var st map[string]any
	decodeData(t, rec.Body.Bytes(), &st)
	assert.Equal(t, opened.ID.String(), st["id"])
	assert.Equal(t, "pending", st["state"])
	assert.Equal(t, "release 7", st["note"])
	assert.NotContains(t, rec.Body.String(), opened.Ticket)

	// The opening is audited, without the ticket.
	var details string
	require.Eventually(t, func() bool {
		return f.db.QueryRowContext(t.Context(), `SELECT COALESCE(details::text, '') FROM audit_logs
			WHERE resource_type='static_deploy' AND resource_id=$1 AND action='create'`, opened.ID.String()).Scan(&details) == nil
	}, 5*time.Second, 50*time.Millisecond)
	assert.NotContains(t, details, strings.TrimPrefix(opened.Ticket, "phsd_"))
	assert.Contains(t, details, f.site.Name)
}

// A deploy opens only on a site that has the feature on, on a node that
// serves static sites, of an account that is active, with a short note.
func TestStaticDeployOpenRefusals(t *testing.T) {
	f := setupStaticSite(t)
	requireDeployError(t, f.openDeploy(t, `{}`), http.StatusConflict, "static_site_disabled")
	parked := f.addDomain(t, models.DomainTypeParked, f.site.DocumentRoot, &f.site.ID)
	requireDeployError(t, f.do(t, http.MethodPost, staticDeploysPath(parked.ID), `{}`), http.StatusConflict, "static_site_disabled")

	f.turnOn(t)
	requireDeployError(t, f.openDeploy(t, `{"note":"`+strings.Repeat("é", 201)+`"}`), http.StatusUnprocessableEntity, "invalid_note")
	requireDeployError(t, f.openDeploy(t, `{`), http.StatusBadRequest, "invalid_request_body")
	assert.Equal(t, http.StatusCreated, f.openDeploy(t, `{"note":"`+strings.Repeat("é", 200)+`"}`).Code)
	assert.Equal(t, http.StatusCreated, f.openDeploy(t, ``).Code, "a CI job may send no body")

	f.beat(t, nil, time.Now())
	requireDeployError(t, f.openDeploy(t, `{}`), http.StatusConflict, "node_unsupported")
	f.beat(t, []string{models.StaticSitesCapability}, time.Now())

	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	requireDeployError(t, f.openDeploy(t, `{}`), http.StatusForbidden, "account_suspended")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='active' WHERE id=$1`, f.accountID)
	require.NoError(t, err)

	other := f.addDomain(t, models.DomainTypeAddon, "public_html/other", nil)
	requireDeployError(t, f.do(t, http.MethodGet, staticDeploysPath(other.ID)+"/"+uuid.NewString(), ""), http.StatusNotFound, "deploy_not_found")
	d := openStaticDeploy(t, f, models.StaticDeploySourceSession)
	requireDeployError(t, f.do(t, http.MethodGet, staticDeploysPath(other.ID)+"/"+d.ID.String(), ""), http.StatusNotFound, "deploy_not_found")
	requireDeployError(t, f.do(t, http.MethodGet, staticDeploysPath(f.site.ID)+"/nope", ""), http.StatusNotFound, "deploy_not_found")
}

// An account holds at most ten tickets that still upload; finished and
// ended deploys free their place.
func TestStaticDeployTenOpenTickets(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	for i := range 10 {
		require.Equal(t, http.StatusCreated, f.openDeploy(t, `{}`).Code, "ticket %d", i+1)
	}
	requireDeployError(t, f.openDeploy(t, `{}`), http.StatusConflict, "too_many_open_deploys")

	var ids []uuid.UUID
	rows, err := f.db.QueryContext(t.Context(), `SELECT id FROM static_deploys WHERE account_id=$1 ORDER BY created_at LIMIT 2`, f.accountID)
	require.NoError(t, err)
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Close())
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='failed', error_code='upload_lost' WHERE id=$1`, ids[0])
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET ticket_expires_at=NOW() - interval '1 second' WHERE id=$1`, ids[1])
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, f.openDeploy(t, `{}`).Code)
	require.Equal(t, http.StatusCreated, f.openDeploy(t, `{}`).Code)
	requireDeployError(t, f.openDeploy(t, `{}`), http.StatusConflict, "too_many_open_deploys")
}

// Opens of several sites of one account at once: exactly ten tickets
// open, however they interleave.
func TestStaticDeployTenthTicketRace(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	domains := []uuid.UUID{f.site.ID}
	for _, dir := range []string{"second", "third", "fourth"} {
		d := f.addDomain(t, models.DomainTypeAddon, "public_html/"+dir, nil)
		require.Equal(t, http.StatusOK, f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`).Code)
		domains = append(domains, d.ID)
	}

	const perDomain = 6
	for round := range 3 {
		_, err := f.db.ExecContext(t.Context(), `DELETE FROM static_deploys WHERE account_id=$1`, f.accountID)
		require.NoError(t, err)
		codes := make(chan int, len(domains)*perDomain)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, domain := range domains {
			for range perDomain {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					codes <- f.do(t, http.MethodPost, staticDeploysPath(domain), `{}`).Code
				}()
			}
		}
		close(start)
		wg.Wait()
		close(codes)
		count := map[int]int{}
		for code := range codes {
			count[code]++
		}
		assert.Equal(t, map[int]int{http.StatusCreated: 10, http.StatusConflict: len(domains)*perDomain - 10}, count, "round %d", round)
		var open int
		require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM static_deploys WHERE account_id=$1`, f.accountID).Scan(&open))
		require.Equal(t, 10, open, "round %d", round)
	}
}

// A deploy opened with an API token records the token, so revoking it
// ends the ticket.
func TestStaticDeployOpenedWithAnAPIToken(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	userID := ownerOfAccount(t, f)
	raw, hash, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	token := &models.APIToken{UserID: userID, Name: "ci", TokenHash: hash, Scopes: []string{"sites:domain:" + f.site.ID.String()}}
	require.NoError(t, repo.NewAPITokenRepo(f.db).Create(t.Context(), token))

	users := repo.NewUserRepo(f.db)
	router := chi.NewRouter()
	router.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(f.db), users, []string{testSecret}, nil))
	router.Use(mw.RequireRole(models.RoleAccount))
	router.Use(mw.AccountScope(f.db))
	account.NewHandler(f.db, config.Load(), service.NewAuditLogger(f.db), service.NewEventDispatcher(), nil).Routes(router)

	rec := doJSON(t, router, raw, http.MethodPost, staticDeploysPath(f.site.ID), `{}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var opened struct {
		ID uuid.UUID `json:"id"`
	}
	decodeData(t, rec.Body.Bytes(), &opened)
	d, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), opened.ID)
	require.NoError(t, err)
	assert.Equal(t, models.StaticDeploySourceAPIToken, d.Source)
	require.NotNil(t, d.APITokenID)
	assert.Equal(t, token.ID, *d.APITokenID)
	require.NotNil(t, d.CreatedBy)
	assert.Equal(t, userID, *d.CreatedBy)

	other := f.addDomain(t, models.DomainTypeAddon, "public_html/other", nil)
	assert.Equal(t, http.StatusForbidden, doJSON(t, router, raw, http.MethodPost, staticDeploysPath(other.ID), `{}`).Code,
		"a one-site token opens deploys of its site only")
}

// A lower limit set by the operator is in the next deploy's answer.
func TestStaticDeployOpenUsesTheLimitsInForce(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	settings := repo.NewSystemSettingsRepo(f.db)
	require.NoError(t, settings.SetMany(t.Context(), map[string]string{
		staticsite.SettingMaxArchiveBytes: "1048576", staticsite.SettingMaxEntries: "10",
	}))
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(context.WithoutCancel(t.Context()), `DELETE FROM system_settings WHERE key IN ($1, $2)`,
			staticsite.SettingMaxArchiveBytes, staticsite.SettingMaxEntries)
	})
	rec := f.openDeploy(t, `{}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var opened struct {
		Limits staticsite.Limits `json:"limits"`
	}
	decodeData(t, rec.Body.Bytes(), &opened)
	assert.Equal(t, staticsite.Limits{
		ArchiveBytes: 1 << 20, ExtractedBytes: staticsite.MaxExtractedBytes, Entries: 10, SliceBytes: staticsite.SliceBytes,
	}, opened.Limits)

	st := decodeStaticStatus(t, f.do(t, http.MethodGet, staticSitePath(f.site.ID), ""))
	assert.EqualValues(t, 1<<20, st["limits"].(map[string]any)["archive_bytes"], "the status shows the same limits")
}

func ownerOfAccount(t *testing.T, f *staticSiteFixture) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT user_id FROM accounts WHERE id=$1`, f.accountID).Scan(&id))
	return id
}
