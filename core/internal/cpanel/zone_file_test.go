package cpanel

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImportSkipsDNSRecordsTheNodeRefuses(t *testing.T) {
	reason, skip := skipImportedDNSRecord(DNSRecordEntry{Zone: "example.com", Name: "shop", Type: "A", Content: "not-an-ip", TTL: 300})
	require.True(t, skip)
	require.Contains(t, reason, "invalid A record")
	_, skip = skipImportedDNSRecord(DNSRecordEntry{Zone: "example.com", Name: "shop", Type: "CNAME", Content: "edge", TTL: 300})
	require.False(t, skip)
}

func TestParseZoneFileSaysWhatItCannotUse(t *testing.T) {
	recs := ParseZoneFile("example.com", []string{
		"  IN A 192.0.2.1",
		"$GENERATE 1-9 host$ A 192.0.2.$",
		"www IN",
		"www.example.net. IN A 192.0.2.1",
		"x IN CAA 0 issue ca.example;note",
		"x IN CAA 0 issue \"ca.example\";note",
		"$ORIGIN .",
		"y.example.com IN CNAME edge.example.net",
		"z.example.com IN TXT ( \"never closed\"",
		"last.example.com IN A 192.0.2.1",
	})
	var got []string
	for _, r := range recs {
		got = append(got, r.Type+" "+r.Name+" "+r.Content+" | "+r.Problem)
	}
	require.Equal(t, []string{
		"A  192.0.2.1 | no name on the first record",
		"$GENERATE  1-9 host$ A 192.0.2.$ | unsupported directive",
		" www  | no type or no value",
		"A www.example.net. 192.0.2.1 | the name is outside the zone example.com",
		"CAA x 0 issue ca.example ; | ",
		`CAA x 0 issue "ca.example" | `,
		"CNAME y edge.example.net. | ",
		`TXT z "never closed" "last.example.com" "IN" "A" "192.0.2.1" | a parenthesis is not closed`,
	}, got)
}

func TestZoneFileEscapedBlanksAndQuotes(t *testing.T) {
	recs := ParseZoneFile("example.com", []string{
		`one IN TXT two\ words end`,
		`two IN TXT a\"b c`,
		`three IN CAA 0 issue ca\ \ example`,
		`four IN CAA 0 issue ca\ `,
	})
	require.Len(t, recs, 4)
	require.Equal(t, `"two\ words" "end"`, recs[0].Content)
	require.Equal(t, `"a\"b" "c"`, recs[1].Content)
	require.Equal(t, `0 issue ca\ \ example`, recs[2].Content)
	require.Equal(t, `0 issue ca\ `, recs[3].Content)
}

func TestZoneOwnerNeverBecomesAnotherName(t *testing.T) {
	for _, owner := range []string{"@.example.com.", "example.com..", "www.example.com..", `www\.example.com.`} {
		recs := ParseZoneFile("example.com", []string{owner + " IN A 192.0.2.1", "  IN A 192.0.2.2"})
		require.Len(t, recs, 2)
		for _, rec := range recs {
			require.NotEmpty(t, rec.Problem, "owner %q became %q", owner, rec.Name)
		}
	}
	recs := ParseZoneFile("example.com", []string{"@ IN A 192.0.2.1", `www\. IN A 192.0.2.2`})
	require.Len(t, recs, 2)
	require.Equal(t, "@", recs[0].Name)
	require.Empty(t, recs[0].Problem)
	require.Equal(t, `www\.`, recs[1].Name)
	require.Empty(t, recs[1].Problem)
}

func TestZoneOriginPreservesLabelBoundaries(t *testing.T) {
	recs := ParseZoneFile("example.com", []string{
		"$ORIGIN shop.example.com.",
		"www IN CNAME .bad",
		"$ORIGIN sale\\.",
		"www IN CNAME @",
		"$ORIGIN example.com..",
		"www IN A 192.0.2.1",
	})
	require.Len(t, recs, 3)
	_, skip := skipImportedDNSRecord(recs[0].DNSRecordEntry)
	require.True(t, skip, "a malformed target became %q", recs[0].Content)
	require.Equal(t, "www.sale\\..shop", recs[1].Name)
	require.Equal(t, "sale\\..shop.example.com.", recs[1].Content)
	require.NotEmpty(t, recs[2].Problem)
}
