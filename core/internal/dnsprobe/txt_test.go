package dnsprobe

import (
	"net/netip"
	"testing"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// A TXT lookup asks the recursive resolver only, follows its CNAME answer
// and joins each record's strings.
func TestLookupTXT(t *testing.T) {
	f := newFakeDNS(t)
	f.txts["_phpanel-verify.example.com."] = []string{"phpanel-verify=0123abcd", "v=other"}
	f.cnames["_phpanel-verify.alias.example."] = "_phpanel-verify.example.com."
	c := f.checker()

	got, err := c.LookupTXT(t.Context(), "_phpanel-verify.Example.COM")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"phpanel-verify=0123abcd", "v=other"}, got)

	got, err = c.LookupTXT(t.Context(), "_phpanel-verify.alias.example.")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"phpanel-verify=0123abcd", "v=other"}, got)

	got, err = c.LookupTXT(t.Context(), "_phpanel-verify.missing.example")
	require.NoError(t, err)
	require.Empty(t, got)

	_, err = c.LookupTXT(t.Context(), "bad..name")
	require.ErrorIs(t, err, errInvalidDomain)

	none := NewDelegationChecker([]netip.AddrPort{}, netguard.New(netguard.Options{}), f.exchange)
	_, err = none.LookupTXT(t.Context(), "_phpanel-verify.example.com")
	require.ErrorIs(t, err, errNoResolver)
}

func TestLookupTXTOnlyUsesResolvedOwner(t *testing.T) {
	f := newFakeDNS(t)
	f.tamper[f.resolver.Addr()] = func(r *dns.Msg) {
		r.Answer = append(r.Answer, &dns.TXT{Hdr: dns.RR_Header{
			Name: "unrelated.example.", Rrtype: dns.TypeTXT, Class: dns.ClassINET,
		}, Txt: []string{"unrelated"}})
	}
	got, err := f.checker().LookupTXT(t.Context(), "_phpanel-verify.example.com")
	require.NoError(t, err)
	require.Empty(t, got)
}
