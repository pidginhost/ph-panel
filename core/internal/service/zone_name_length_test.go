package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/domainname"
	"github.com/pidginhost/phpanel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// maxDNSName is the longest presentation-format DNS name without the
// trailing dot (RFC 1035 3.1).
const maxDNSName = 253

// The zone name cap is the DNS name limit less the longest owner name the
// panel or the agent generates in front of a zone's name. A longer
// generated name added later fails here instead of leaving zones whose
// records can never be served.
func TestMaxZoneNameLengthFitsGeneratedNames(t *testing.T) {
	const zone = "example.com"
	mail := &mailDNSResult{mailIPv4: "192.0.2.25", mailIPv6: "2001:db8::25", dkim: &agentv1.DKIMRecord{
		// The agent's fixed selector (phpanel-server-agent
		// internal/provisioner/mail/dkim.go dkimSelector).
		Present: true, Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=AAAA",
	}}
	owners := []string{"www"} // default address, dns_hooks.go
	for _, mode := range []string{"", "testing", "enforce"} {
		for _, routing := range []string{"", models.DomainMailRoutingRemote} {
			for _, rec := range buildDomainMailDNS(zone, "panel.example.net", mail, nil, routing, mode) {
				owners = append(owners, rec.Name)
			}
		}
	}
	// Names the agent writes: the SOA RNAME (knot seedDefaultSOA) and the
	// ACME DNS-01 challenge owner.
	owners = append(owners, "hostmaster", "_acme-challenge")

	longest := ""
	for _, owner := range owners {
		if owner != "@" && len(owner) > len(longest) {
			longest = owner
		}
	}
	require.Equal(t, "phpanel._domainkey", longest, "the constant's comment names the longest generated owner")
	require.Equal(t, maxDNSName-len(longest+"."), domainname.MaxZoneNameLength)

	// dns_zones.admin_email is varchar(255) and holds "admin.<zone>.".
	name := domainnametest.OfLength("u"+uuid.NewString()[:8], domainname.MaxZoneNameLength)
	require.LessOrEqual(t, len("admin."+name+"."), 255)
	for _, owner := range owners {
		if owner != "@" {
			require.LessOrEqual(t, len(owner+"."+name), maxDNSName, owner)
		}
	}
	require.Greater(t, len(longest+"."+name+"x"), maxDNSName, "one more character must not fit")
	require.True(t, strings.HasSuffix(name, ".example.com"))
}

// Paths that write a new domain without the API's name policy (orphan
// adoption, operator tooling) still refuse a name its zone cannot serve.
func TestAddDomainRefusesZoneNameTooLong(t *testing.T) {
	db, account, _ := resourceEventFixture(t)
	for _, tc := range []struct {
		length int
		want   error
	}{{235, ErrDomainNameTooLong}, {234, nil}} {
		d := &models.Domain{AccountID: account, Name: domainnametest.OfLength("d"+uuid.NewString()[:8], tc.length),
			Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
		err := NewLimitChecker(db).AddDomain(t.Context(), d)
		if tc.want != nil {
			require.ErrorIs(t, err, tc.want)
			var n int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE name=$1`, d.Name).Scan(&n))
			require.Zero(t, n)
			continue
		}
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id=$1`, d.ID) })
	}
}

func TestAddDomainStoresCanonicalZoneName(t *testing.T) {
	db, account, _ := resourceEventFixture(t)
	name := domainnametest.OfLength("absolute"+uuid.NewString()[:8], domainname.MaxZoneNameLength)
	d := &models.Domain{AccountID: account, Name: strings.ToUpper(name) + ".",
		Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
	require.NoError(t, NewLimitChecker(db).AddDomain(t.Context(), d))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id=$1`, d.ID) })
	var stored string
	require.NoError(t, db.QueryRow(`SELECT name FROM domains WHERE id=$1`, d.ID).Scan(&stored))
	require.Equal(t, name, stored)
	require.Equal(t, name, d.Name)
}
