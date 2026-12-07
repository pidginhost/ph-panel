package account_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func domainNamesRouter(db *sql.DB, panelURL string) *chi.Mux {
	cfg := config.Load()
	cfg.PublicURL = panelURL
	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, repo.NewUserRepo(db), nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	account.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil).Routes(router)
	return router
}

func requireErrorCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var resp struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &resp), string(body))
	require.Equal(t, want, resp.Error, string(body))
}

func TestAddDomainValidatesAndCanonicalisesNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	_, otherDB, _, otherID := setupAccountRouter(t)
	t.Cleanup(func() { _ = otherDB.Close() })
	suffix := uuid.NewString()[:8]
	router := domainNamesRouter(db, "https://panel-"+suffix+".example.net/")
	token := accountToken(t, userID)

	victim := &models.Domain{AccountID: otherID, Name: "victim-" + suffix + ".example.com", Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), victim))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", victim.ID) })

	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"Victim-" + strings.ToUpper(suffix) + ".Example.COM", http.StatusConflict, "domain_already_exists"},
		{"www.victim-" + suffix + ".example.com", http.StatusConflict, "domain_owned_by_another_account"},
		{"localhost", http.StatusUnprocessableEntity, "reserved_domain_name"},
		{"printer.local", http.StatusUnprocessableEntity, "reserved_domain_name"},
		{"intranet", http.StatusUnprocessableEntity, "invalid_domain_name"},
		{"bad_name.example.com", http.StatusUnprocessableEntity, "invalid_domain_name"},
		{"panel-" + suffix + ".example.net", http.StatusUnprocessableEntity, "reserved_domain_name"},
		// Its DKIM owner name would pass the DNS name limit.
		{domainnametest.OfLength("long-"+suffix, 235), http.StatusUnprocessableEntity, "domain_name_too_long"},
	}
	for _, tc := range cases {
		rec := doJSON(t, router, token, "POST", "/domains", `{"name":"`+tc.name+`","type":"addon"}`)
		require.Equalf(t, tc.status, rec.Code, "POST %q: %s", tc.name, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), tc.code)
	}

	longest := domainnametest.OfLength("longest-"+suffix, 234)
	requireStatus(t, doJSON(t, router, token, "POST", "/domains", `{"name":"`+longest+`","type":"parked"}`), http.StatusCreated)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE name = $1", longest) })

	rec := doJSON(t, router, token, "POST", "/domains", `{"name":"MiXeD-`+suffix+`.Example.COM.","type":"addon"}`)
	requireStatus(t, rec, http.StatusCreated)
	var created struct {
		Data struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.Equal(t, "mixed-"+suffix+".example.com", created.Data.Name)
	var stored string
	require.NoError(t, db.QueryRow(`SELECT name FROM domains WHERE id = $1`, created.Data.ID).Scan(&stored))
	require.Equal(t, "mixed-"+suffix+".example.com", stored)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE account_id = $1 AND name ILIKE '%victim-'||$2||'%'`,
		accountID, suffix).Scan(&count))
	require.Zero(t, count, "a refused name was stored")
}

// A subdomain whose full name another account already hosts as a domain
// would give two tenants the same vhost and DNS name.
func TestAddSubdomainRefusesHostedName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	_, otherDB, _, otherID := setupAccountRouter(t)
	t.Cleanup(func() { _ = otherDB.Close() })
	router := domainNamesRouter(db, "")
	token := accountToken(t, userID)

	parentID := mainDomainID(t, db, accountID)
	var parentName string
	require.NoError(t, db.QueryRow(`SELECT name FROM domains WHERE id = $1`, parentID).Scan(&parentName))
	clash := &models.Domain{AccountID: otherID, Name: "shop." + parentName, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	// Legacy overlaps must still be refused after admission becomes atomic.
	require.NoError(t, db.QueryRow(`INSERT INTO domains (account_id, name, type, document_root, status)
        VALUES ($1, $2, $3, $4, $5) RETURNING id`, clash.AccountID, clash.Name, clash.Type,
		clash.DocumentRoot, clash.Status).Scan(&clash.ID))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", clash.ID) })

	rec := doJSON(t, router, token, "POST", "/domains/"+parentID+"/subdomains", `{"prefix":"shop","document_root":"public_html/shop"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "subdomain_already_exists")

	rec = doJSON(t, router, token, "POST", "/domains/"+parentID+"/subdomains", `{"prefix":"blog","document_root":"public_html/blog"}`)
	requireStatus(t, rec, http.StatusCreated)
}
