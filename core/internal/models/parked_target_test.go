package models_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestSiteFolder(t *testing.T) {
	for _, tc := range []struct {
		home, root, want string
	}{
		{"/home/alice", "", "public_html"},
		{"/home/alice", "   ", "public_html"},
		{"/home/alice", "public_html", "public_html"},
		{"/home/alice", "public_html/", "public_html"},
		{"/home/alice", "/home/alice/public_html", "public_html"},
		{"/home/alice", "/home/alice/public_html/", "public_html"},
		{"/home/alice/", "/home/alice//sites//shop/", "sites/shop"},
		{" /home/alice ", " /home/alice/shop ", "shop"},
		{"/home/alice", "/home/alicex/shop", "/home/alicex/shop"},
		{"/home/alice", "/home/alice", "/home/alice"},
		{"/home/alice", "/srv/site", "/srv/site"},
		{"", "/public_html/", "/public_html"},
		{"", "public_html", "public_html"},
		// Only spaces are trimmed, as in the migration that filled the
		// existing parked domains.
		{"/home/alice", "\tshop", "\tshop"},
	} {
		require.Equal(t, tc.want, models.SiteFolder(tc.home, tc.root), "%q in %q", tc.root, tc.home)
	}
}

func TestParkedTargets(t *testing.T) {
	id := func(n byte) uuid.UUID { return uuid.UUID{15: n} }
	domain := func(n byte, typ, root, status string) models.Domain {
		return models.Domain{ID: id(n), Type: typ, DocumentRoot: root, Status: status}
	}
	const live, deleted, suspended = models.DomainStatusActive, models.DomainStatusDeleted, "suspended"
	domains := []models.Domain{
		// Parked domains listed before the sites they show.
		domain(10, models.DomainTypeParked, "public_html", live),
		domain(11, models.DomainTypeParked, "/home/alice/shop/", live),
		domain(12, models.DomainTypeParked, "shared", live),
		domain(13, models.DomainTypeParked, "solo", live),
		domain(14, models.DomainTypeParked, "sub", live),
		domain(15, models.DomainTypeParked, "public_html", deleted),
		domain(16, models.DomainTypeParked, "nowhere", live),
		domain(1, models.DomainTypeAddon, "/home/alice/public_html", live),
		domain(2, models.DomainTypeMain, "shop", live),
		domain(3, models.DomainTypeAddon, "shared", live),
		domain(4, models.DomainTypeAddon, "/home/alice/shared", suspended),
		domain(5, models.DomainTypeAddon, "solo", live),
		domain(6, models.DomainTypeAddon, "solo", deleted),
		domain(7, models.DomainTypeSubdomain, "sub", live),
		domain(8, models.DomainTypeParked, "public_html", live),
	}
	require.Equal(t, map[uuid.UUID]uuid.UUID{
		id(10): id(1),
		id(11): id(2),
		id(13): id(5),
		id(8):  id(1),
	}, models.ParkedTargets("/home/alice", domains))
	require.Empty(t, models.ParkedTargets("/home/alice", nil))
}
