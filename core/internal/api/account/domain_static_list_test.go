package account_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainsForSingleSiteToken(t *testing.T) {
	f := setupStaticSite(t)
	plain := f.addDomain(t, models.DomainTypeAddon, "public_html/plain", nil)
	enabled := f.addDomain(t, models.DomainTypeAddon, "public_html/enabled", nil)
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{DomainID: enabled.ID, SPAMode: "auto"}))
	f.addDomain(t, models.DomainTypeParked, enabled.DocumentRoot, &enabled.ID)
	list := func(query string) []models.Domain {
		r := f.do(t, http.MethodGet, "/domains"+query, "")
		require.Equal(t, http.StatusOK, r.Code)
		var domains []models.Domain
		decodeData(t, r.Body.Bytes(), &domains)
		return domains
	}
	require.GreaterOrEqual(t, len(list("")), 3, plain.Name)
	filtered := list("?static_sites=true")
	require.Len(t, filtered, 1)
	require.Equal(t, enabled.ID, filtered[0].ID)
}
