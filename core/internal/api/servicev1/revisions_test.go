package servicev1

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const (
	revisionsPath    = "/accounts/a/revisions"
	turnOff          = `{"enabled":false,"delete_versions":true}`
	revisionsMissing = `{"available":false,"enabled":false,"keep":0,"pending":false,"versions":null,"bytes":null}`
)

func (f *siteFixture) beat(t *testing.T, at time.Time, caps ...string) {
	t.Helper()
	require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{NodeID: f.node.ID, ReceivedAt: at, Capabilities: caps}))
}

// audited lists the actions of this client's log that begin with prefix.
func (f *siteFixture) audited(t *testing.T, prefix string) []string {
	t.Helper()
	f.handler.audit.Flush()
	rows, err := f.db.QueryContext(t.Context(), `SELECT action FROM audit_logs WHERE actor_credential_id=$1
		AND resource_type='service_account' AND resource_id='a' AND starts_with(action,$2) ORDER BY created_at, id`, f.credential.ID, prefix)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	actions := []string{}
	for rows.Next() {
		var action string
		require.NoError(t, rows.Scan(&action))
		actions = append(actions, action)
	}
	require.NoError(t, rows.Err())
	return actions
}

// activations lists the details of this client's logged activations.
func (f *siteFixture) activations(t *testing.T) []string {
	t.Helper()
	f.handler.audit.Flush()
	rows, err := f.db.QueryContext(t.Context(), `SELECT COALESCE(details::text,'') FROM audit_logs
		WHERE actor_credential_id=$1 AND action='service.release.activate' ORDER BY created_at, id`, f.credential.ID)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	all := []string{}
	for rows.Next() {
		var details string
		require.NoError(t, rows.Scan(&details))
		all = append(all, details)
	}
	require.NoError(t, rows.Err())
	return all
}

func (f *siteFixture) confirmRevisions(t *testing.T, account uuid.UUID) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_revisions SET confirmed_version=version WHERE account_id=$1`, account)
	require.NoError(t, err)
}

func TestServiceRevisions(t *testing.T) {
	f := newSiteFixture(t)
	account := f.ensure(t, "a", "owner", 1)
	f.handler.audit = service.NewAuditLogger(f.db)
	node := &testSiteNode{revisions: &agentv1.RevisionsState{Set: true, Keep: 5, Revisions: 12, Bytes: 1 << 20}}
	f.serve(node)
	get := func(want string) {
		t.Helper()
		require.JSONEq(t, want, f.call(t, "GET", revisionsPath, "", 200).Body.String())
	}
	put := func(body, want string) {
		t.Helper()
		require.JSONEq(t, want, f.call(t, "PUT", revisionsPath, body, 200).Body.String())
	}
	refused := func(body string, status int, code string) {
		t.Helper()
		require.Equal(t, code, siteJSON(t, f.call(t, "PUT", revisionsPath, body, status))["code"], body)
	}

	get(revisionsMissing)
	refused(`{"enabled":true}`, 409, "node_unsupported")
	refused(turnOff, 409, "node_unsupported")

	f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
	get(`{"available":true,"enabled":false,"keep":0,"pending":true,"versions":12,"bytes":1048576}`)
	for _, body := range []string{``, `{}`, `[]`, `null`, `{"enabled":null}`, `{"delete_versions":true}`, `{"enabled":1}`, `{"enabled":true,"keep":9}`, `{"enabled":true}{}`} {
		refused(body, 400, "invalid_json")
	}
	require.Empty(t, f.audited(t, "service.revisions"))

	on := `{"available":true,"enabled":true,"keep":5,"pending":true,"versions":12,"bytes":1048576}`
	put(`{"enabled":true,"delete_versions":true}`, on)
	put(`{"enabled":true}`, on)
	require.Equal(t, []string{"service.revisions.on"}, f.audited(t, "service.revisions"))
	f.confirmRevisions(t, account)
	settled := `{"available":true,"enabled":true,"keep":5,"pending":false,"versions":12,"bytes":1048576}`
	get(settled)

	refused(`{"enabled":false}`, 422, "confirmation_required")
	refused(`{"enabled":false,"delete_versions":false}`, 422, "confirmation_required")
	get(settled)

	// The choice is stored while the node is down.
	node.revisions = nil
	f.beat(t, time.Now().Add(-time.Hour), models.StaticSitesCapability, models.StaticRevisionsCapability)
	off := `{"available":true,"enabled":false,"keep":0,"pending":true,"versions":null,"bytes":null}`
	put(turnOff, off)
	put(`{"enabled":false}`, off)
	get(off)
	require.Equal(t, []string{"service.revisions.on", "service.revisions.off"}, f.audited(t, "service.revisions"))
}

func TestServiceRevisionsOfAnAccount(t *testing.T) {
	f, other := newSiteFixture(t), newSiteFixture(t)
	account := f.ensure(t, "a", "owner", 1)
	f.serve(&testSiteNode{})
	f.beat(t, time.Now(), models.StaticRevisionsCapability)
	refused := func(from *siteFixture, method, path string, status int, code string) {
		t.Helper()
		body := ""
		if method == "PUT" {
			body = `{"enabled":true}`
		}
		require.Equal(t, code, siteJSON(t, from.call(t, method, path, body, status))["code"])
	}
	for _, method := range []string{"GET", "PUT"} {
		refused(other, method, revisionsPath, 404, "account_not_found")
		refused(f, method, "/accounts/unknown/revisions", 404, "account_not_found")
	}
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET billing_hold=true WHERE id=$1`, account)
	require.NoError(t, err)
	refused(f, "PUT", revisionsPath, 403, "account_suspended")
	require.Equal(t, false, siteJSON(t, f.call(t, "GET", revisionsPath, "", 200))["enabled"])
	f.call(t, "DELETE", "/accounts/a", "", 202)
	for _, method := range []string{"GET", "PUT"} {
		refused(f, method, revisionsPath, 409, "ref_used")
	}
}

func TestServiceIncompleteRelease(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "owner", 1)
	site := "/accounts/a/sites/" + f.domain
	f.call(t, "PUT", site, "{}", 200)
	f.handler.audit = service.NewAuditLogger(f.db)
	live, older := uuid.NewString(), uuid.NewString()
	current := &agentv1.SiteRelease{Id: live, CreatedAt: timestamppb.Now(), Bytes: 12, Live: true}
	node := &testSiteNode{live: current, releases: []*agentv1.SiteRelease{
		current, {Id: older, CreatedAt: timestamppb.Now(), Bytes: 10, StoredBytes: 7, Incomplete: true},
	}}
	f.serve(node)
	path := site + "/releases"

	var releases []map[string]any
	require.NoError(t, json.Unmarshal(f.call(t, "GET", path, "", 200).Body.Bytes(), &releases))
	require.Len(t, releases, 2)
	require.Equal(t, float64(0), releases[0]["stored_bytes"])
	require.Equal(t, false, releases[0]["incomplete"])
	require.Equal(t, float64(7), releases[1]["stored_bytes"])
	require.Equal(t, true, releases[1]["incomplete"])

	activate := path + "/" + older + "/activate"
	node.lacks = &agentv1.SiteError{Code: "revision_incomplete", Message: "Some files are gone.", Count: 23, Paths: []string{"<b>\x1b\xff.html"}}
	for _, body := range []string{"", "{}", `{"accept_incomplete":false}`} {
		require.JSONEq(t, `{"code":"revision_incomplete","message":"Some files are gone.","count":23,"paths":["<b>\u001b?.html"]}`,
			f.call(t, "POST", activate, body, 422).Body.String())
	}
	node.lacks = &agentv1.SiteError{Code: "revision_incomplete", Message: "Marked."}
	require.JSONEq(t, `{"code":"revision_incomplete","message":"Marked.","count":0,"paths":[]}`, f.call(t, "POST", activate, "", 422).Body.String())
	require.Equal(t, live, node.live.GetId())

	started := f.activations(t)
	require.Len(t, started, 4)
	for _, body := range []string{`{"accept":true}`, `{"accept_incomplete":"yes"}`, `[]`} {
		require.Equal(t, "invalid_json", siteJSON(t, f.call(t, "POST", activate, body, 400))["code"])
	}
	require.Equal(t, "invalid_json", siteJSON(t, f.call(t, "DELETE", path+"/"+older, `{"accept_incomplete":true}`, 400))["code"])
	require.Equal(t, started, f.activations(t))

	require.Equal(t, older, siteJSON(t, f.call(t, "POST", activate, `{"accept_incomplete":true}`, 200))["id"])
	require.Equal(t, older, node.live.GetId())
	logged := f.activations(t)
	require.Len(t, logged, 5)
	for _, details := range logged[:4] {
		require.NotContains(t, details, "accept_incomplete")
	}
	require.JSONEq(t, `{"accept_incomplete":true}`, logged[4])
}
