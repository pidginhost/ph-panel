package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Only a root that names a site's current link is worth a query.
func TestMayServeStaticSite(t *testing.T) {
	for root, want := range map[string]bool{
		"sites/x.example/current":             true,
		"sites/x.example/current/":            true,
		"/home/u/sites/x.example/current":     true,
		"/home/u//sites/x.example//current//": true,
		" sites/x.example/current ":           true,
		"":                                    false,
		"public_html":                         false,
		"current":                             false,
		"sites/current":                       false,
		"sites/x.example/current/assets":      false,
		"site/x.example/current":              false,
		"/home/u/public_html/x.example":       false,
	} {
		require.Equal(t, want, mayServeStaticSite(root), "%q", root)
	}
}

func TestStaticSiteProto(t *testing.T) {
	release := uuid.New()
	site := func(name, typ, root string) *models.LiveStaticSite {
		return &models.LiveStaticSite{
			Name: name, Type: typ, DocumentRoot: root, HomeDir: "/home/u",
			SPAMode: models.StaticSPAModeAuto, ActiveRelease: release,
		}
	}
	domain := func(name, typ, root string) *models.Domain {
		return &models.Domain{Name: name, Type: typ, DocumentRoot: root}
	}
	want := func(name string) *agentv1.StaticSite {
		return &agentv1.StaticSite{SpaMode: "auto", ReleaseId: release.String(), Site: name}
	}
	for _, tc := range []struct {
		name   string
		domain *models.Domain
		site   *models.LiveStaticSite
		want   *agentv1.StaticSite
	}{
		{"no live site", domain("x.ro", "addon", "sites/x.ro/current"), nil, nil},
		{"own site, relative root", domain("x.ro", "addon", "sites/x.ro/current"),
			site("x.ro", "addon", "sites/x.ro/current"), want("x.ro")},
		{"own site, absolute root in the home", domain("x.ro", "main", "/home/u/sites/x.ro/current/"),
			site("x.ro", "main", "/home/u/sites/x.ro/current/"), want("x.ro")},
		{"own site, absolute root outside the home", domain("x.ro", "main", "/srv/sites/x.ro/current"),
			site("x.ro", "main", "/srv/sites/x.ro/current"), nil},
		{"own site, root of another site", domain("x.ro", "addon", "sites/y.ro/current"),
			site("x.ro", "addon", "sites/y.ro/current"), nil},
		{"parked on its site", domain("p.ro", "parked", "/home/u/sites/x.ro/current"),
			site("x.ro", "addon", "sites/x.ro/current"), want("x.ro")},
		{"parked, folder of another site", domain("p.ro", "parked", "sites/y.ro/current"),
			site("x.ro", "addon", "sites/x.ro/current"), nil},
		{"parked, site not switched", domain("p.ro", "parked", "sites/x.ro/current"),
			site("x.ro", "addon", "public_html"), nil},
		{"parked on a parked domain", domain("p.ro", "parked", "sites/x.ro/current"),
			site("x.ro", "parked", "sites/x.ro/current"), nil},
		{"parked on a subdomain", domain("p.ro", "parked", "sites/x.ro/current"),
			site("x.ro", "subdomain", "sites/x.ro/current"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := staticSiteProto(tc.domain, tc.site)
			require.True(t, proto.Equal(tc.want, got), "got %v, want %v", got, tc.want)
		})
	}
}
