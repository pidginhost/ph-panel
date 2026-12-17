package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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
		{"example.com", "public_html/.htaccess", 1, HtaccessEquivalent, "redirect"},
		// The main site's file sits above the addon's root: Apache applies it
		// there too, but not as an exact equivalent.
		{"shop.example", "public_html/.htaccess", 1, HtaccessManual, "redirect"},
		{"shop.example", "public_html/shop/.htaccess", 1, HtaccessUnsupported, "headers"},
		{"shop.example", "public_html/shop/img/.htaccess", 0, HtaccessUnsupported, "not_checked"},
	}, findings, "a folder no site serves is left out")
	assert.Contains(t, plan.Warnings, "shop.example: 2 .htaccess rules have no PH Panel equivalent; see the .htaccess report")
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
