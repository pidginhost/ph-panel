package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type paxEntry struct {
	name, body, omitted string
}

func buildPAXArchive(t *testing.T, entries []paxEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.omitted != "" {
			hdr.Format = tar.FormatPAX
			hdr.PAXRecords = map[string]string{htaccessOmittedPAXKey: e.omitted}
		}
		require.NoError(t, tw.WriteHeader(hdr))
		_, err := tw.Write([]byte(e.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

type siteFinding struct {
	Domain, File string
	Line         int
	Status       string
	Feature      string
}

func TestParseReportsHtaccessPerSite(t *testing.T) {
	archive := buildPAXArchive(t, []paxEntry{
		{name: "cpmove-bob/cp/bob", body: "DNS=example.com\n"},
		{name: "cpmove-bob/userdata/main", body: "main_domain: example.com\naddon_domains:\n  shop.example: shop.example.com\nsub_domains:\n  - blog.example.com\n"},
		{name: "cpmove-bob/userdata/bob/example.com", body: "documentroot: /home/bob/public_html\n"},
		{name: "cpmove-bob/userdata/bob/shop.example", body: "documentroot: /home/bob/public_html/shop\n"},
		{name: "cpmove-bob/userdata/bob/blog.example.com", body: "documentroot: /home/bob/blog\n"},
		{name: "cpmove-bob/homedir/public_html/.htaccess", body: "Redirect 301 /old https://example.com/new\n"},
		{name: "cpmove-bob/homedir/public_html/shop/.htaccess", body: "Header set X-A b\n"},
		{name: "cpmove-bob/homedir/public_html/shop/img/.htaccess", omitted: htaccessOmittedTooLarge},
		{name: "cpmove-bob/homedir/private/.htaccess", body: "Header set X-B c\n"},
		{name: "cpmove-bob/homedir/public_html/index.php", body: "<?php"},
	})

	plan, err := Parse(bytes.NewReader(archive))
	require.NoError(t, err)

	var findings []siteFinding
	for _, f := range plan.Htaccess {
		findings = append(findings, siteFinding{f.Domain, f.File, f.Line, f.Status, f.Feature})
	}
	assert.Equal(t, []siteFinding{
		{"example.com", "public_html/.htaccess", 1, HtaccessManual, "redirect"},
		// The main site's file sits above the addon's root: Apache applies it
		// there too, but not as an exact equivalent.
		{"shop.example", "public_html/.htaccess", 1, HtaccessManual, "redirect"},
		{"shop.example", "public_html/shop/.htaccess", 1, HtaccessManual, "headers"},
		{"shop.example", "public_html/shop/img/.htaccess", 0, HtaccessUnsupported, "not_checked"},
	}, findings, "a folder no site serves is left out")
	assert.Contains(t, plan.Warnings, "shop.example: 1 .htaccess rule has no PH Panel equivalent; see the .htaccess report")
	for _, w := range plan.Warnings {
		assert.NotContains(t, w, "example.com:")
	}
}

func TestParseHtaccessIsAlwaysAList(t *testing.T) {
	plan, err := Parse(bytes.NewReader(buildPAXArchive(t, []paxEntry{{name: "cpmove-bob/cp/bob", body: "DNS=example.com\n"}})))
	require.NoError(t, err)
	require.NotNil(t, plan.Htaccess)
	assert.Empty(t, plan.Htaccess)
}

func TestParseCapsTheHtaccessReport(t *testing.T) {
	entries := []paxEntry{
		{name: "cpmove-bob/userdata/main", body: "main_domain: example.com\n"},
		{name: "cpmove-bob/userdata/bob/example.com", body: "documentroot: /home/bob/public_html\n"},
	}
	var rules bytes.Buffer
	for range htaccessMaxFindingsPerFile {
		rules.WriteString("Header set X-A b\n")
	}
	for i := range htaccessMaxFindings/htaccessMaxFindingsPerFile + 2 {
		entries = append(entries, paxEntry{name: "cpmove-bob/homedir/public_html/" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "/.htaccess", body: rules.String()})
	}
	plan, err := Parse(bytes.NewReader(buildPAXArchive(t, entries)))
	require.NoError(t, err)
	assert.Len(t, plan.Htaccess, htaccessMaxFindings)
	assert.Contains(t, plan.Warnings, "the .htaccess report stops after 5000 rules")
}

func TestParseCountsHtaccessFilesPastTheLimit(t *testing.T) {
	entries := []paxEntry{
		{name: "cpmove-bob/userdata/main", body: "main_domain: example.com\n"},
		{name: "cpmove-bob/userdata/bob/example.com", body: "documentroot: /home/bob/public_html\n"},
		{name: "cpmove-bob/homedir/public_html/a/.htaccess", omitted: htaccessOmittedTooMany},
		{name: "cpmove-bob/homedir/public_html/b/.htaccess", omitted: htaccessOmittedTooMany},
	}
	plan, err := Parse(bytes.NewReader(buildPAXArchive(t, entries)))
	require.NoError(t, err)
	assert.Empty(t, plan.Htaccess)
	assert.Contains(t, plan.Warnings, "2 more .htaccess files were not checked")
}

func TestHtaccessUsesImportRoots(t *testing.T) {
	const rule = "RewriteRule ^old$ https://example.net/new [R,L,QSD]"
	archive := buildPAXArchive(t, []paxEntry{
		{name: "cp/bob", body: "DNS=example.com\n"},
		{name: "userdata/main", body: "parked_domains: [alias.example]\nsub_domains: [shop.example.com]\n"},
		{name: "userdata/shop.example.com", body: "documentroot: /home/bob/public_html/shop/"},
		{name: "homedir/.htaccess", body: rule},
		{name: "homedir/public_html/.htaccess", body: rule},
		{name: "homedir/public_html/shop/.htaccess", body: rule},
		{name: "homedir/public_html/shopping/.htaccess", body: rule},
		{name: "outer/inner/homedir/public_html/.htaccess", body: rule},
	})
	plan, err := Parse(bytes.NewReader(archive))
	require.NoError(t, err)
	var got []string
	for _, f := range plan.Htaccess {
		got = append(got, f.Domain+" "+f.File+" "+f.Status)
	}
	assert.Equal(t, []string{
		"example.com .htaccess manual", "example.com public_html/.htaccess equivalent", "example.com public_html/shopping/.htaccess equivalent",
		"shop.example.com .htaccess manual", "shop.example.com public_html/.htaccess manual", "shop.example.com public_html/shop/.htaccess equivalent",
		"alias.example .htaccess manual", "alias.example public_html/.htaccess equivalent", "alias.example public_html/shopping/.htaccess equivalent",
	}, got)
}

func TestHtaccessArchiveBounds(t *testing.T) {
	body := "Header set X-A b\n"
	exact := body + strings.Repeat(" ", htaccessMaxBodyBytes-len(body))
	entries := []paxEntry{
		{name: "cp/bob", body: "DNS=example.com\n"},
		{name: "userdata/example.com", body: "documentroot: /home/bob/public_html"},
		{name: "homedir/public_html/exact/.htaccess", body: exact},
		{name: "homedir/public_html/large/.htaccess", body: exact + " "},
		{name: "homedir/public_html/marked/.htaccess", body: body, omitted: htaccessOmittedTooMany},
		{name: "homedir/public_html/\x1b\n" + strings.Repeat("a", 500) + "/.htaccess", body: body},
	}
	for i := 4; i < htaccessMaxFiles; i++ {
		entries = append(entries, paxEntry{name: "homedir/empty/.htaccess"})
	}
	entries = append(entries, paxEntry{name: "homedir/public_html/past/.htaccess", body: body})
	plan, err := Parse(bytes.NewReader(buildPAXArchive(t, entries)))
	require.NoError(t, err)
	require.Len(t, plan.Htaccess, 4)
	assert.Equal(t, "headers", plan.Htaccess[0].Feature)
	assert.Equal(t, "not_checked", plan.Htaccess[1].Feature)
	assert.Equal(t, "public_html/marked/.htaccess", plan.Htaccess[2].File)
	assert.Equal(t, "headers", plan.Htaccess[2].Feature)
	assert.NotContains(t, plan.Htaccess[3].File, "\x1b")
	assert.NotContains(t, plan.Htaccess[3].File, "\n")
	assert.LessOrEqual(t, len(plan.Htaccess[3].File), htaccessMaxText)
	assert.Contains(t, plan.Warnings, "1 more .htaccess file was not checked")
}

func TestHtaccessOnlyReadsAgentPathsAsRules(t *testing.T) {
	archive := buildPAXArchive(t, []paxEntry{
		{name: "cp/bob", body: "DNS=example.com\n"},
		{name: "outer/inner/homedir/cp/.htaccess", body: "USER=unexpected\n"},
		{name: "homedir/public_html/.htaccess ", body: "Options +Indexes"},
		{name: "homedir\\public_html\\.htaccess", body: "Options +Indexes"},
		{name: "./homedir/public_html/.htaccess", body: "Options -Indexes"},
	})
	plan, err := Parse(bytes.NewReader(archive))
	require.NoError(t, err)
	assert.Equal(t, "bob", plan.Username)
	require.Len(t, plan.Htaccess, 1)
	assert.Equal(t, HtaccessCovered, plan.Htaccess[0].Status)
}

func TestParseHtaccessImportsParentHeadersFirst(t *testing.T) {
	archive := buildPAXArchive(t, []paxEntry{
		{name: "cp/bob", body: "DNS=example.com\n"},
		{name: "homedir/public_html/blog/.htaccess", body: "Header always set X-Example child"},
		{name: "homedir/public_html/.htaccess", body: "Header always set X-Example parent"},
	})
	plan, err := Parse(bytes.NewReader(archive))
	require.NoError(t, err)
	require.Len(t, plan.Htaccess, 2)
	require.NotNil(t, plan.Htaccess[0].Rule)
	require.NotNil(t, plan.Htaccess[1].Rule)
	assert.Equal(t, "/*", plan.Htaccess[0].Rule.Path)
	assert.Equal(t, "/blog/*", plan.Htaccess[1].Rule.Path)
}
