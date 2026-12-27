package account_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func staticReleasesPath(domainID uuid.UUID) string { return staticSitePath(domainID) + "/releases" }

func (f *staticSiteFixture) activate(t *testing.T, release string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodPost, staticReleasesPath(f.site.ID)+"/"+release+"/activate", "")
}

func (f *staticSiteFixture) deleteRelease(t *testing.T, release string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodDelete, staticReleasesPath(f.site.ID)+"/"+release, "")
}

// servedSite turns the fixture's site on and gives it two versions on the
// node: the live one, without a deploy, and an older one made by a deploy
// with the note "note".
func (f *staticSiteFixture) servedSite(t *testing.T) (live, older uuid.UUID) {
	t.Helper()
	f.turnOn(t)
	live = f.makeLive(t, f.site)
	older = openStaticDeploy(t, f, models.StaticDeploySourceSession).ID
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='kept', finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW() WHERE id=$1`, older)
	require.NoError(t, err)
	made := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	f.agent.set(func(a *staticSiteAgent) {
		a.releases = []*agentv1.SiteRelease{
			{Id: live.String(), CreatedAt: timestamppb.New(made.Add(time.Hour)), Files: 2, Bytes: 20, Live: true},
			{Id: older.String(), CreatedAt: timestamppb.New(made), Files: 1, Bytes: 10, Previous: true},
		}
	})
	f.agent.takeCalls()
	return live, older
}

func (f *staticSiteFixture) requireAudited(t *testing.T, action string, release uuid.UUID, times int) {
	t.Helper()
	var n int
	require.Eventually(t, func() bool {
		return f.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM audit_logs WHERE resource_type='static_release'
			AND resource_id=$1 AND action=$2 AND details->>'domain'=$3`, release.String(), action, f.site.Name).Scan(&n) == nil && n >= times
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, times, n)
}

func TestStaticSiteReleaseList(t *testing.T) {
	f := setupStaticSite(t)
	live, older := f.servedSite(t)
	// The panel believes that another version is live.
	wrong := uuid.New()
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_sites SET active_release=$2 WHERE domain_id=$1`, f.site.ID, wrong)
	require.NoError(t, err)
	rec := f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"data":[
		{"id":"`+live.String()+`","created_at":"2026-05-04T04:02:01Z","files":2,"bytes":20,"note":"","live":true,"previous":false,"stored_bytes":0,"incomplete":false},
		{"id":"`+older.String()+`","created_at":"2026-05-04T03:02:01Z","files":1,"bytes":10,"note":"note","live":false,"previous":true,"stored_bytes":0,"incomplete":false}
	]}`, rec.Body.String())
	assert.Equal(t, live, *f.staticRow(t, f.site.ID).ActiveRelease)

	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = status.Error(codes.Unavailable, "down") })
	requireDeployError(t, f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), ""), http.StatusServiceUnavailable, "node_unavailable")
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = status.Error(codes.Unimplemented, "old") })
	requireDeployError(t, f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), ""), http.StatusConflict, "node_unsupported")
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr, a.releases = nil, nil })
	rec = f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "")
	require.JSONEq(t, `{"data":[]}`, rec.Body.String(), "an empty list, not null")
}

func TestStaticSiteReleaseActivate(t *testing.T) {
	f := setupStaticSite(t)
	live, older := f.servedSite(t)
	rec := f.activate(t, older.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"data":{"id":"`+older.String()+`","created_at":"2026-05-04T03:02:01Z","files":1,"bytes":10,
		"note":"note","live":true,"previous":false,"stored_bytes":0,"incomplete":false,"notices":["a notice"]}}`, rec.Body.String())
	assert.Equal(t, older, *f.staticRow(t, f.site.ID).ActiveRelease)
	f.requireAudited(t, models.AuditActivate, older, 1)
	require.Equal(t, http.StatusOK, f.activate(t, older.String()).Code, "again")
	f.requireAudited(t, models.AuditActivate, older, 2)

	for _, id := range []string{uuid.NewString(), "nope"} {
		requireDeployError(t, f.activate(t, id), http.StatusNotFound, "release_missing")
	}
	for _, code := range []string{"config_invalid", "rules_rejected", "quota_exceeded", "path_conflict", "deploy_refused"} {
		f.agent.set(func(a *staticSiteAgent) {
			a.refusal = &agentv1.SiteError{Code: code, Message: "Unknown option \"x\".", Line: 4}
		})
		rec = f.activate(t, live.String())
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		require.JSONEq(t, `{"error":"`+code+`","data":{"message":"Unknown option \"x\".","line":4}}`, rec.Body.String())
	}
	f.agent.set(func(a *staticSiteAgent) { a.refusal, a.releaseErr = nil, status.Error(codes.Unavailable, "down") })
	requireDeployError(t, f.activate(t, live.String()), http.StatusServiceUnavailable, "node_unavailable")
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = nil })
	assert.Equal(t, older, *f.staticRow(t, f.site.ID).ActiveRelease)
	f.requireAudited(t, models.AuditActivate, live, 6) // whatever became of them
}

// A site with kept versions and none live is published.
func TestStaticSiteReleaseActivateTheFirst(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	release := uuid.New()
	f.agent.set(func(a *staticSiteAgent) {
		a.releases = []*agentv1.SiteRelease{{Id: release.String(), CreatedAt: timestamppb.Now(), Files: 1, Bytes: 10}}
		a.getSite = &agentv1.GetSiteResponse{
			VhostLoaded: true, Live: &agentv1.SiteRelease{Id: release.String(), Live: true},
			Settings: &agentv1.SiteSettings{SpaSource: "auto"},
		}
	})
	rec := f.activate(t, release.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	row := f.staticRow(t, f.site.ID)
	assert.True(t, row.Confirmed)
	assert.Equal(t, release, *row.ActiveRelease)
	assert.Equal(t, f.site.DocumentRoot, *row.PreviousDocumentRoot)
	assert.Equal(t, models.StaticDocumentRoot(f.site.Name), f.domain(t, f.site.ID).DocumentRoot)
	require.Len(t, f.agent.takeCalls(), 1)
}

func TestStaticSiteReleaseRefusals(t *testing.T) {
	f := setupStaticSite(t)
	_, older := f.servedSite(t)
	both := func(status int, code string) {
		t.Helper()
		requireDeployError(t, f.activate(t, older.String()), status, code)
		requireDeployError(t, f.deleteRelease(t, older.String()), status, code)
	}
	dep := openStaticDeploy(t, f, models.StaticDeploySourceSession)
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='applying',
		finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW() WHERE id=$1`, dep.ID)
	require.NoError(t, err)
	requireDeployError(t, f.activate(t, older.String()), http.StatusConflict, "deploy_running")
	requireDeployError(t, f.deleteRelease(t, dep.ID.String()), http.StatusConflict, "deploy_running")
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='failed', error_code='x' WHERE id=$1`, dep.ID)
	require.NoError(t, err)

	activations, holder := repo.NewStaticActivationRepo(f.db), uuid.New()
	require.NoError(t, activations.Start(t.Context(), f.site.ID, older, holder, time.Minute))
	both(http.StatusConflict, "activation_running")
	require.NoError(t, activations.Drop(t.Context(), f.site.ID, holder))

	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	both(http.StatusForbidden, "account_suspended")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='active' WHERE id=$1`, f.accountID)
	require.NoError(t, err)

	parked := f.addDomain(t, models.DomainTypeParked, f.site.DocumentRoot, &f.site.ID)
	off := f.addDomain(t, models.DomainTypeAddon, "public_html/other", nil)
	for _, c := range []struct {
		domain uuid.UUID
		status int
		code   string
	}{
		{parked.ID, http.StatusUnprocessableEntity, "domain_not_eligible"},
		{off.ID, http.StatusConflict, "static_site_disabled"},
		{uuid.New(), http.StatusNotFound, "domain_not_found"},
	} {
		base := staticReleasesPath(c.domain) + "/" + older.String()
		requireDeployError(t, f.do(t, http.MethodPost, base+"/activate", ""), c.status, c.code)
		requireDeployError(t, f.do(t, http.MethodDelete, base, ""), c.status, c.code)
	}
	requireDeployError(t, f.do(t, http.MethodGet, staticReleasesPath(parked.ID), ""), http.StatusUnprocessableEntity, "domain_not_eligible")
	requireDeployError(t, f.do(t, http.MethodGet, staticReleasesPath(uuid.New()), ""), http.StatusNotFound, "domain_not_found")
	f.requireAudited(t, models.AuditActivate, older, 0)
	f.requireAudited(t, models.AuditDelete, older, 0)
}

// The domains of another account are not found, also by an owner of one.
func TestStaticSiteReleaseOfAnotherAccount(t *testing.T) {
	f, other := setupStaticSite(t), setupStaticSite(t)
	_, older := f.servedSite(t)
	base := staticReleasesPath(f.site.ID)
	requireDeployError(t, other.do(t, http.MethodGet, base, ""), http.StatusNotFound, "domain_not_found")
	requireDeployError(t, other.do(t, http.MethodPost, base+"/"+older.String()+"/activate", ""), http.StatusNotFound, "domain_not_found")
	requireDeployError(t, other.do(t, http.MethodDelete, base+"/"+older.String(), ""), http.StatusNotFound, "domain_not_found")
}

func TestStaticSiteReleaseDelete(t *testing.T) {
	f := setupStaticSite(t)
	live, older := f.servedSite(t)
	requireDeployError(t, f.deleteRelease(t, live.String()), http.StatusConflict, "release_live")
	requireDeployError(t, f.deleteRelease(t, "nope"), http.StatusNotFound, "release_missing")
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = status.Error(codes.Unavailable, "down") })
	requireDeployError(t, f.deleteRelease(t, older.String()), http.StatusServiceUnavailable, "node_unavailable")
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = nil })

	rec := f.deleteRelease(t, older.String())
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Body.String())
	dep, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), older)
	require.NoError(t, err)
	assert.Equal(t, models.StaticDeployRemoved, dep.State)
	f.requireAudited(t, models.AuditDelete, older, 2) // the first one's answer was lost
	f.requireAudited(t, models.AuditDelete, live, 1)

	rec = f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "")
	var env struct {
		Data []struct {
			ID uuid.UUID `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	require.Len(t, env.Data, 1)
	assert.Equal(t, live, env.Data[0].ID)
}

// The version the node's link names although none is live.
func TestStaticSiteReleaseDeleteTheLinked(t *testing.T) {
	f := setupStaticSite(t)
	f.turnOn(t)
	linked, other := uuid.NewString(), uuid.NewString()
	f.agent.set(func(a *staticSiteAgent) {
		a.linked = linked
		a.releases = []*agentv1.SiteRelease{{Id: linked, CreatedAt: timestamppb.Now()}, {Id: other, CreatedAt: timestamppb.Now()}}
	})
	requireDeployError(t, f.deleteRelease(t, linked), http.StatusConflict, "release_linked")
	require.Equal(t, http.StatusNoContent, f.deleteRelease(t, other).Code)
	assert.Empty(t, f.agent.takeCalls())
	rec := f.deleteRelease(t, linked)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"RemoveSite " + f.site.Name}, f.agent.takeCalls())
	require.NotNil(t, f.staticRow(t, f.site.ID), "the site stays on")
	require.JSONEq(t, `{"data":[]}`, f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "").Body.String())
}

// The customer is told only that the node did not answer; the operator
// finds the reason in the log.
func TestStaticSiteNodeUnavailableIsLogged(t *testing.T) {
	f := setupStaticSite(t)
	_, older := f.servedSite(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f.agent.set(func(a *staticSiteAgent) { a.releaseErr = status.Error(codes.Unavailable, "the disk is full") })
	rec := f.deleteRelease(t, older.String())
	requireDeployError(t, rec, http.StatusServiceUnavailable, "node_unavailable")
	assert.NotContains(t, rec.Body.String(), "the disk is full")
	assert.Contains(t, logs.String(), "the disk is full")
	assert.Contains(t, logs.String(), f.site.Name)
}

func TestStaticSiteReleaseAfterShutdown(t *testing.T) {
	f := setupStaticSite(t)
	live, older := f.servedSite(t)
	f.handler.Shutdown()
	requireDeployError(t, f.activate(t, older.String()), http.StatusInternalServerError, "static_site_update_failed")
	requireDeployError(t, f.deleteRelease(t, older.String()), http.StatusInternalServerError, "static_site_update_failed")
	assert.Equal(t, live, *f.staticRow(t, f.site.ID).ActiveRelease)
	f.requireAudited(t, models.AuditActivate, older, 0)
}
