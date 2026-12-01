package account_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/api/account"
	"github.com/pidginhost/phpanel/core/internal/config"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// ownershipFixture is two tenants sharing one router. The router's event
// dispatcher runs the production DNS hooks, so a subdomain request that
// slipped past the ownership check would write into the victim's zone
// exactly as it does in a real deployment.
type ownershipFixture struct {
	router        *chi.Mux
	db            *sql.DB
	attackerToken string
	attackerID    uuid.UUID
	victimToken   string
	victimDomain  string
	victimZoneID  uuid.UUID
}

func newOwnershipFixture(t *testing.T) *ownershipFixture {
	t.Helper()
	_, db, attackerUser, attackerID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	_, victimDB, victimUser, victimID := setupAccountRouter(t)
	t.Cleanup(func() { victimDB.Close() }) //nolint:errcheck
	useFleetNameservers(t, "ns1.fleet.test")

	f := &ownershipFixture{
		router:        ownershipTestRouter(db),
		db:            db,
		attackerToken: accountToken(t, attackerUser),
		attackerID:    attackerID,
		victimToken:   accountToken(t, victimUser),
		victimDomain:  mainDomainID(t, db, victimID),
	}

	// Listing records as the owner creates the zone, the same way the DNS
	// tab does on first open.
	if rec := doJSON(t, f.router, f.victimToken, "GET", "/domains/"+f.victimDomain+"/dns/records", ""); rec.Code != http.StatusOK {
		t.Fatalf("seed victim zone: got %d: %s", rec.Code, rec.Body.String())
	}
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(f.victimDomain))
	if err != nil || zone == nil {
		t.Fatalf("load victim zone: %v", err)
	}
	f.victimZoneID = zone.ID
	return f
}

func ownershipTestRouter(db *sql.DB) *chi.Mux {
	events := service.NewEventDispatcher()
	service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db),
		repo.NewDomainRepo(db), repo.NewNodeRepo(db), repo.NewAccountRepo(db), service.NewZoneCreator(db))
	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, repo.NewUserRepo(db), nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	account.NewHandler(db, config.Load(), service.NewAuditLogger(db), events, nil).Routes(router)
	return router
}

// zoneSnapshot renders every record in a zone as "TYPE name content",
// sorted, so two snapshots compare equal only when nothing was added,
// removed or rewritten.
func zoneSnapshot(t *testing.T, db *sql.DB, zoneID uuid.UUID) []string {
	t.Helper()
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zoneID)
	if err != nil {
		t.Fatalf("list zone records: %v", err)
	}
	out := make([]string, 0, len(records))
	for _, rec := range records {
		out = append(out, rec.Type+" "+rec.Name+" "+rec.Content)
	}
	sort.Strings(out)
	return out
}

func zoneHasRecord(snapshot []string, recType, name string) bool {
	prefix := recType + " " + name + " "
	for _, line := range snapshot {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body.String())
	}
}

func subdomainStatus(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var status string
	if err := db.QueryRowContext(t.Context(), `SELECT status FROM subdomains WHERE id=$1`, id).Scan(&status); err != nil {
		t.Fatalf("load subdomain %s: %v", id, err)
	}
	return status
}

func TestSubdomainRoutesRejectForeignDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newOwnershipFixture(t)

	// The victim's own subdomain. The DNS hook publishing its A record is
	// the positive control: it proves the hook runs in this harness, so the
	// "zone unchanged" assertions below cannot pass vacuously.
	shopID := requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST",
		"/domains/"+f.victimDomain+"/subdomains", `{"prefix":"shop","document_root":"public_html/shop"}`), "victim subdomain")
	before := zoneSnapshot(t, f.db, f.victimZoneID)
	if !zoneHasRecord(before, "A", "shop") {
		t.Fatalf("victim zone lacks the A record for its own subdomain; DNS hook not wired: %v", before)
	}

	t.Run("list", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "GET", "/domains/"+f.victimDomain+"/subdomains", "")
		requireStatus(t, rec, http.StatusNotFound)
		if strings.Contains(rec.Body.String(), "shop") || strings.Contains(rec.Body.String(), shopID) {
			t.Fatalf("foreign subdomain leaked in response: %s", rec.Body.String())
		}
	})

	t.Run("add", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "POST", "/domains/"+f.victimDomain+"/subdomains",
			`{"prefix":"evil","document_root":"public_html/evil"}`)
		requireStatus(t, rec, http.StatusNotFound)
		var count int
		if err := f.db.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM subdomains WHERE domain_id=$1 AND prefix='evil'`, f.victimDomain,
		).Scan(&count); err != nil {
			t.Fatalf("count subdomains: %v", err)
		}
		if count != 0 {
			t.Fatalf("attacker subdomain row written under victim domain (%d rows)", count)
		}
		after := zoneSnapshot(t, f.db, f.victimZoneID)
		if strings.Join(after, "\n") != strings.Join(before, "\n") {
			t.Fatalf("victim zone changed:\nbefore %v\nafter  %v", before, after)
		}
	})

	t.Run("remove", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "DELETE", "/subdomains/"+shopID, "")
		requireStatus(t, rec, http.StatusNotFound)
		if got := subdomainStatus(t, f.db, shopID); got != models.DomainStatusActive {
			t.Fatalf("victim subdomain status = %q after foreign delete, want active", got)
		}
		after := zoneSnapshot(t, f.db, f.victimZoneID)
		if strings.Join(after, "\n") != strings.Join(before, "\n") {
			t.Fatalf("victim zone changed:\nbefore %v\nafter  %v", before, after)
		}
	})

	t.Run("remove unknown id", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "DELETE", "/subdomains/"+uuid.NewString(), "")
		requireStatus(t, rec, http.StatusNotFound)
	})

	t.Run("remove malformed id", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "DELETE", "/subdomains/not-a-uuid", "")
		requireStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("owner can remove", func(t *testing.T) {
		rec := doJSON(t, f.router, f.victimToken, "DELETE", "/subdomains/"+shopID, "")
		requireStatus(t, rec, http.StatusOK)
		if got := subdomainStatus(t, f.db, shopID); got != models.DomainStatusDeleted {
			t.Fatalf("subdomain status = %q after owner delete, want deleted", got)
		}
		if zoneHasRecord(zoneSnapshot(t, f.db, f.victimZoneID), "A", "shop") {
			t.Fatal("A record for the removed subdomain is still published")
		}
		again := doJSON(t, f.router, f.victimToken, "DELETE", "/subdomains/"+shopID, "")
		requireStatus(t, again, http.StatusNotFound)
	})
}

func TestEmailAccountRoutesRejectForeignDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newOwnershipFixture(t)

	requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST",
		"/domains/"+f.victimDomain+"/email-accounts", `{"local_part":"info","password":"victim-pass"}`), "victim mailbox")

	t.Run("list", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "GET", "/domains/"+f.victimDomain+"/email-accounts", "")
		requireStatus(t, rec, http.StatusNotFound)
		if strings.Contains(rec.Body.String(), `"info"`) {
			t.Fatalf("foreign mailbox leaked in response: %s", rec.Body.String())
		}
	})

	t.Run("create", func(t *testing.T) {
		rec := doJSON(t, f.router, f.attackerToken, "POST", "/domains/"+f.victimDomain+"/email-accounts",
			`{"local_part":"admin","password":"attacker-pass"}`)
		requireStatus(t, rec, http.StatusNotFound)
		var count int
		if err := f.db.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM email_accounts WHERE domain_id=$1 AND local_part='admin'`, f.victimDomain,
		).Scan(&count); err != nil {
			t.Fatalf("count mailboxes: %v", err)
		}
		if count != 0 {
			t.Fatalf("attacker mailbox written under victim domain (%d rows)", count)
		}
	})

	t.Run("owner still lists own mailboxes", func(t *testing.T) {
		rec := doJSON(t, f.router, f.victimToken, "GET", "/domains/"+f.victimDomain+"/email-accounts", "")
		requireStatus(t, rec, http.StatusOK)
		var resp struct {
			Data []struct {
				LocalPart string `json:"local_part"`
			} `json:"data"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Data) != 1 || resp.Data[0].LocalPart != "info" {
			t.Fatalf("owner mailbox list = %+v, want only info", resp.Data)
		}
	})
}

// TestInstallAppOnSubdomainRejectsForeignParent covers a subdomain row that
// carries the caller's account but hangs off another tenant's domain, the
// shape AddSubdomain wrote before it checked domain ownership. Such a row
// must not keep driving installs for a hostname in the other tenant's zone.
func TestInstallAppOnSubdomainRejectsForeignParent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, attackerUser, attackerID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	_, victimDB, _, victimID := setupAccountRouter(t)
	defer victimDB.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	router := accountRouterWithInstallDialer(t, db, startInstallAgentStub(t, stub))
	placeAccountOnAgentNode(t, db, attackerID)

	subRepo := repo.NewSubdomainRepo(db)
	rogue := &models.Subdomain{
		DomainID:     uuid.MustParse(mainDomainID(t, db, victimID)),
		AccountID:    attackerID,
		Prefix:       "rogue",
		DocumentRoot: "public_html/rogue",
		Status:       models.DomainStatusActive,
	}
	// Current writers reject this legacy shape, so seed it directly.
	if err := db.QueryRow(`INSERT INTO subdomains (domain_id, account_id, prefix, document_root, status)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, rogue.DomainID, rogue.AccountID, rogue.Prefix,
		rogue.DocumentRoot, rogue.Status).Scan(&rogue.ID); err != nil {
		t.Fatalf("seed rogue subdomain: %v", err)
	}
	t.Cleanup(func() { _ = subRepo.Delete(t.Context(), rogue.ID) })

	slug := "rogue-sub-" + uuid.NewString()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	rec := doSubdomainInstall(t, router, accountToken(t, attackerUser), rogue.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "T"}, ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for a subdomain under a foreign domain, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := len(stub.snapInstallReqs()); n != 0 {
		t.Fatalf("agent InstallApp called %d times for a foreign parent domain, want 0", n)
	}
}

// TestForeignIDsAnswerNotFound covers the handlers that already refused a
// foreign row but said so with 403, which confirms to the caller that the
// id exists. Each must answer exactly like a missing row and leave the
// victim's data alone.
func TestForeignIDsAnswerNotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newOwnershipFixture(t)

	jobID := requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST", "/cron-jobs",
		`{"schedule":"* * * * *","command":"echo victim"}`), "victim cron job")
	tokenID := requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST", "/api-tokens",
		`{"name":"victim-token","scopes":["account:read"]}`), "victim api token")

	domains := repo.NewDomainRepo(f.db)
	before, err := domains.FindByID(t.Context(), uuid.MustParse(f.victimDomain))
	if err != nil || before == nil {
		t.Fatalf("load victim domain: %v", err)
	}

	cases := []struct {
		method, path, body string
	}{
		{"GET", "/domains/" + f.victimDomain, ""},
		{"PATCH", "/domains/" + f.victimDomain + "/document-root", `{"document_root":"public_html/taken"}`},
		{"PATCH", "/domains/" + f.victimDomain + "/ssl", `{"enabled":false}`},
		{"PUT", "/domains/" + f.victimDomain + "/ssl/custom", `{"cert":"x","key":"y"}`},
		{"DELETE", "/domains/" + f.victimDomain + "/ssl/custom", ""},
		{"DELETE", "/domains/" + f.victimDomain, ""},
		{"PUT", "/cron-jobs/" + jobID, `{"schedule":"* * * * *","command":"echo attacker"}`},
		{"DELETE", "/cron-jobs/" + jobID, ""},
		{"DELETE", "/api-tokens/" + tokenID, ""},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := doJSON(t, f.router, f.attackerToken, tc.method, tc.path, tc.body)
			requireStatus(t, rec, http.StatusNotFound)
			if strings.Contains(rec.Body.String(), "not_your_") {
				t.Fatalf("response still distinguishes a foreign row: %s", rec.Body.String())
			}
		})
	}

	after, err := domains.FindByID(t.Context(), before.ID)
	if err != nil || after == nil {
		t.Fatalf("reload victim domain: %v", err)
	}
	if after.Status != before.Status || after.DocumentRoot != before.DocumentRoot ||
		after.SSLEnabled != before.SSLEnabled || after.SSLMode != before.SSLMode {
		t.Fatalf("victim domain changed: before %+v after %+v", before, after)
	}
	job, err := repo.NewCronJobRepo(f.db).FindByID(t.Context(), uuid.MustParse(jobID))
	if err != nil || job == nil || job.Command != "echo victim" {
		t.Fatalf("victim cron job changed or removed: %+v (err %v)", job, err)
	}
	tok, err := repo.NewAPITokenRepo(f.db).FindByID(t.Context(), uuid.MustParse(tokenID))
	if err != nil || tok == nil {
		t.Fatalf("victim api token removed (err %v)", err)
	}
}

func TestRemoveSubdomainRejectsForeignParent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newOwnershipFixture(t)
	subID := requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST",
		"/domains/"+f.victimDomain+"/subdomains", `{"prefix":"legacy","document_root":"public_html/legacy"}`), "legacy subdomain")
	// Reproduce a row created before parent ownership was enforced, while
	// retaining a real DNS record to detect unauthorized deletion.
	_, err := f.db.ExecContext(t.Context(), `UPDATE subdomains SET account_id=$1 WHERE id=$2`, f.attackerID, subID)
	require.NoError(t, err)
	before := zoneSnapshot(t, f.db, f.victimZoneID)
	require.True(t, zoneHasRecord(before, "A", "legacy"))

	rec := doJSON(t, f.router, f.attackerToken, "DELETE", "/subdomains/"+subID, "")
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Equal(t, models.DomainStatusActive, subdomainStatus(t, f.db, subID))
	assert.Equal(t, before, zoneSnapshot(t, f.db, f.victimZoneID))
}

func TestMailboxMutationsRejectForeignParent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newOwnershipFixture(t)
	id := requireCreatedID(t, doJSON(t, f.router, f.victimToken, "POST",
		"/domains/"+f.victimDomain+"/email-accounts", `{"local_part":"legacy","password":"original-pass"}`), "legacy mailbox")
	_, err := f.db.ExecContext(t.Context(), `UPDATE email_accounts SET account_id=$1 WHERE id=$2`, f.attackerID, id)
	require.NoError(t, err)
	emails := repo.NewEmailAccountRepo(f.db)
	before, err := emails.FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)
	require.NotNil(t, before)

	for _, tc := range []struct{ method, suffix, body string }{
		{"PATCH", "/password", `{"password":"changed-pass"}`},
		{"PATCH", "/autoresponder", `{"enabled":true,"subject":"Changed","body":"Changed"}`},
		{"PUT", "/filters", `{"filters":[{"name":"drop","field":"subject","operator":"contains","value":"invoice","action":"discard"}]}`},
		{"GET", "/export", ""},
		{"POST", "/import", ""},
		{"GET", "/usage", ""},
		{"POST", "/cleanup", `{"action":"empty_folder","folder":"Trash"}`},
		{"DELETE", "", ""},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			rec := doJSON(t, f.router, f.attackerToken, tc.method, "/email-accounts/"+id+tc.suffix, tc.body)
			assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
			after, err := emails.FindByID(t.Context(), before.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after, "foreign mailbox must remain unchanged")
		})
	}
}

func TestInstallAppOnSubdomainRejectsDeletedSubdomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	router := accountRouterWithInstallDialer(t, db, startInstallAgentStub(t, stub))
	placeAccountOnAgentNode(t, db, accountID)
	token := accountToken(t, userID)
	subID := requireCreatedID(t, doJSON(t, router, token, "POST",
		"/domains/"+mainDomainID(t, db, accountID)+"/subdomains", `{"prefix":"removed","document_root":"public_html/removed"}`), "subdomain")
	requireStatus(t, doJSON(t, router, token, "DELETE", "/subdomains/"+subID, ""), http.StatusOK)
	slug := "removed-sub-" + uuid.NewString()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)

	rec := doSubdomainInstall(t, router, token, subID, slug,
		subdomainInstallBody(map[string]string{"site_title": "T"}, ""))
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Empty(t, stub.snapInstallReqs(), "deleted subdomain must not reach the installer")
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM installed_apps WHERE subdomain_id=$1`, subID).Scan(&count))
	assert.Zero(t, count, "deleted subdomain must not get an installed app")
}
