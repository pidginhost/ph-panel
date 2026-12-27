package account_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const revisionsPath = "/static-revisions"

// auditedChoices lists the choices of earlier versions in the audit log.
func (f *staticSiteFixture) auditedChoices(t *testing.T) []string {
	t.Helper()
	f.audit.Flush()
	rows, err := f.db.QueryContext(t.Context(), `SELECT action || ' ' || details::text FROM audit_logs
		WHERE resource_type='static_revisions' AND resource_id=$1 ORDER BY created_at, id`, f.accountID.String())
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	choices := []string{}
	for rows.Next() {
		var choice string
		require.NoError(t, rows.Scan(&choice))
		choices = append(choices, choice)
	}
	require.NoError(t, rows.Err())
	return choices
}

func TestStaticRevisions(t *testing.T) {
	f := setupStaticSite(t)
	f.agent.set(func(a *staticSiteAgent) {
		a.revisions = &agentv1.RevisionsState{Set: true, Keep: 5, Revisions: 12, Bytes: 1 << 20}
	})
	get := func(want string) {
		t.Helper()
		rec := f.do(t, http.MethodGet, revisionsPath, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.JSONEq(t, `{"data":`+want+`}`, rec.Body.String())
	}
	put := func(body, want string) {
		t.Helper()
		rec := f.do(t, http.MethodPut, revisionsPath, body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.JSONEq(t, `{"data":`+want+`}`, rec.Body.String())
	}
	refused := func(body string, status int, code string) {
		t.Helper()
		requireDeployError(t, f.do(t, http.MethodPut, revisionsPath, body), status, code)
	}

	get(`{"available":false,"enabled":false,"keep":0,"pending":false,"versions":null,"bytes":null}`)
	refused(`{"enabled":true}`, http.StatusConflict, "node_unsupported")

	caps := []string{models.StaticSitesCapability, models.StaticRevisionsCapability}
	f.beat(t, caps, time.Now())
	get(`{"available":true,"enabled":false,"keep":0,"pending":true,"versions":12,"bytes":1048576}`)
	for _, body := range []string{``, `{}`, `[]`, `null`, `{"enabled":null}`, `{"delete_versions":true}`, `{"enabled":1}`, `{"enabled":true,"keep":9}`, `{"enabled":true}{}`} {
		refused(body, http.StatusBadRequest, "invalid_request_body")
	}
	require.Empty(t, f.auditedChoices(t))

	on := `{"available":true,"enabled":true,"keep":5,"pending":true,"versions":12,"bytes":1048576}`
	put(`{"enabled":true,"delete_versions":true}`, on)
	put(`{"enabled":true}`, on)
	require.Equal(t, []string{`update {"enabled": true}`}, f.auditedChoices(t))
	refused(`{"enabled":false}`, http.StatusUnprocessableEntity, "confirmation_required")
	get(on)

	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	refused(`{"enabled":false,"delete_versions":true}`, http.StatusForbidden, "account_suspended")
	get(on)
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='active' WHERE id=$1`, f.accountID)
	require.NoError(t, err)

	// The choice is stored while the node is down.
	f.failDial.Store(true)
	f.beat(t, caps, time.Now().Add(-time.Hour))
	off := `{"available":true,"enabled":false,"keep":0,"pending":true,"versions":null,"bytes":null}`
	put(`{"enabled":false,"delete_versions":true}`, off)
	put(`{"enabled":false}`, off)
	get(off)
	require.Equal(t, []string{`update {"enabled": true}`, `update {"enabled": false}`}, f.auditedChoices(t))
}

// The choice covers every site of the account, so a token that is not for the
// whole account can neither read nor change it.
func TestStaticRevisionsTokens(t *testing.T) {
	f := setupStaticSite(t)
	f.beat(t, []string{models.StaticSitesCapability, models.StaticRevisionsCapability}, time.Now())
	router := tokenAccountRouter(t, f.db)
	account, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	for _, scopes := range [][]string{{"sites:domain:" + f.site.ID.String()}, {"sites:deploy", "sites:read", "account:read"}} {
		token := mintAPIToken(t, f.db, account.UserID, scopes...)
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			rec := bearerRequest(router, token, method, revisionsPath, `{"enabled":true}`)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		}
	}
	choice, err := repo.NewStaticRevisionsRepo(f.db).Find(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Nil(t, choice)

	full := mintAPIToken(t, f.db, account.UserID, "*")
	for _, credential := range []string{full, f.token} {
		for _, body := range []string{`{"enabled":true}`, `{"enabled":false,"delete_versions":true}`} {
			rec := bearerRequest(router, credential, http.MethodPut, revisionsPath, body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		}
		rec := bearerRequest(router, credential, http.MethodGet, revisionsPath, "")
		require.JSONEq(t, `{"data":{"available":true,"enabled":false,"keep":0,"pending":true,"versions":null,"bytes":null}}`, rec.Body.String())
	}
}

func TestStaticSiteReleaseIncomplete(t *testing.T) {
	f := setupStaticSite(t)
	live, older := f.servedSite(t)
	f.agent.set(func(a *staticSiteAgent) {
		a.releases[1].StoredBytes, a.releases[1].Incomplete = 7, true
		a.lacks = &agentv1.SiteError{Code: "revision_incomplete", Message: "Some files are gone.", Count: 23, Paths: []string{"<b>\x1b.html"}}
	})
	var releases []map[string]any
	decodeData(t, f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "").Body.Bytes(), &releases)
	require.Len(t, releases, 2)
	require.Equal(t, float64(7), releases[1]["stored_bytes"])
	require.Equal(t, true, releases[1]["incomplete"])

	path := staticReleasesPath(f.site.ID) + "/" + older.String() + "/activate"
	refused := func(body, want string) {
		t.Helper()
		rec := f.do(t, http.MethodPost, path, body)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		require.JSONEq(t, want, rec.Body.String())
	}
	for _, body := range []string{"", "{}", `{"accept_incomplete":false}`} {
		refused(body, `{"error":"revision_incomplete","data":{"message":"Some files are gone.","line":0,"count":23,"paths":["<b>\u001b.html"]}}`)
	}
	f.agent.set(func(a *staticSiteAgent) {
		a.lacks = &agentv1.SiteError{Code: "revision_incomplete", Message: "Marked."}
	})
	refused("", `{"error":"revision_incomplete","data":{"message":"Marked.","line":0,"count":0,"paths":[]}}`)
	f.requireAudited(t, models.AuditActivate, older, 4)
	for _, body := range []string{`{"accept":true}`, `{"accept_incomplete":"yes"}`, `[]`, `null`, `{}{}`} {
		requireDeployError(t, f.do(t, http.MethodPost, path, body), http.StatusBadRequest, "invalid_request_body")
	}
	f.audit.Flush()
	f.requireAudited(t, models.AuditActivate, older, 4)
	require.Equal(t, live, *f.staticRow(t, f.site.ID).ActiveRelease)

	// A token of this site alone may accept it too.
	account, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	token := mintAPIToken(t, f.db, account.UserID, "sites:domain:"+f.site.ID.String())
	router := chi.NewRouter()
	router.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(f.db), repo.NewUserRepo(f.db), nil, nil), mw.RequireRole(models.RoleAccount), mw.AccountScope(f.db))
	f.handler.Routes(router)
	rec := bearerRequest(router, token, http.MethodPost, path, `{"accept_incomplete":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, older, *f.staticRow(t, f.site.ID).ActiveRelease)
	f.requireAudited(t, models.AuditActivate, older, 5)
	require.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM audit_logs WHERE resource_type='static_release'
		AND resource_id=$1 AND details = jsonb_build_object('domain', $2::text, 'accept_incomplete', true)`, older.String(), f.site.Name))
	require.Equal(t, 4, countRows(t, f.db, `SELECT COUNT(*) FROM audit_logs WHERE resource_type='static_release'
		AND resource_id=$1 AND details = jsonb_build_object('domain', $2::text)`, older.String(), f.site.Name), "the refused ones")
}
