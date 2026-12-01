package account_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// Creation normalizes absolute roots, but cron runs outside the tenant home.
// Finalization must therefore expand the stored root before rendering commands.
func TestSubdomainInstallCronDocumentRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, shape := range []string{"absolute", "relative", "imported"} {
		t.Run(shape, func(t *testing.T) {
			_, db, userID, accountID := setupAccountRouter(t)
			defer db.Close() //nolint:errcheck
			stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
			router := accountRouterWithInstallDialer(t, db, startInstallAgentStub(t, stub))
			placeAccountOnAgentNode(t, db, accountID)
			token := accountToken(t, userID)
			domainID := mainDomainID(t, db, accountID)
			require.NoError(t, repo.NewDomainRepo(db).SetSSLEnabled(t.Context(), uuid.MustParse(domainID), false))
			account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.NotNil(t, account)
			absoluteRoot := account.HomeDir + "/public_html/shop"
			root := absoluteRoot
			if shape == "relative" {
				root = "public_html/shop"
			}
			var sub models.Subdomain
			if shape == "imported" {
				// cPanel imports and existing rows retain absolute document roots.
				sub = models.Subdomain{DomainID: uuid.MustParse(domainID), AccountID: accountID,
					Prefix: "shop", DocumentRoot: root, Status: models.DomainStatusActive}
				require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), &sub))
			} else {
				body, err := json.Marshal(map[string]string{"prefix": "shop", "document_root": root})
				require.NoError(t, err)
				rec := doJSON(t, router, token, http.MethodPost, "/domains/"+domainID+"/subdomains", string(body))
				require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
				var response struct {
					Data models.Subdomain `json:"data"`
				}
				require.NoError(t, json.NewDecoder(rec.Body).Decode(&response))
				sub = response.Data
			}

			slug := "sub-cron-" + uuid.New().String()[:8]
			seedInstallCatalogEntry(t, db, slug, makeCronManifest(slug), true)
			rec := doSubdomainInstall(t, router, token, sub.ID.String(), slug,
				subdomainInstallBody(map[string]string{"site_title": "Shop"}, "small"))
			require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			requests := stub.snapInstallReqs()
			require.Len(t, requests, 1)
			require.Equal(t, sub.DocumentRoot, requests[0].DocumentRoot)
			var response struct {
				Data models.InstalledApp `json:"data"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&response))
			statusURL := "/domains/" + domainID + "/apps/installs/" + response.Data.ID.String()
			cronRepo := repo.NewCronJobRepo(db)
			for range 2 {
				rec = doJSON(t, router, token, http.MethodGet, statusURL, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				jobs, err := cronRepo.ListByInstalledApp(t.Context(), response.Data.ID)
				require.NoError(t, err)
				require.Len(t, jobs, 1)
				require.Equal(t, "wp cron event run --due-now --path='"+absoluteRoot+"'", jobs[0].Command)
			}
		})
	}
}
