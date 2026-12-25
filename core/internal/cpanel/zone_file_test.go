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
