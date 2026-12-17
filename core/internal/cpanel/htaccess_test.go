package cpanel

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// got is a finding reduced to what the fixtures assert.
type got struct {
	Line      int
	Directive string
	Status    string
	Feature   string
}

func classifyFixture(t *testing.T, name string, site htaccessSite) []got {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "htaccess", name)) // #nosec G304 -- fixed test fixture
	require.NoError(t, err)
	return reduce(classifyHtaccess(site, body))
}

func reduce(findings []HtaccessFinding) []got {
	out := make([]got, 0, len(findings))
	for _, f := range findings {
		out = append(out, got{f.Line, f.Directive, f.Status, f.Feature})
	}
	return out
}

func TestClassifyHtaccessFixtures(t *testing.T) {
	root := htaccessSite{Domain: "example.com"}
	tests := []struct {
		fixture string
		site    htaccessSite
		want    []got
	}{
		{"wordpress.htaccess", root, []got{
			{7, "RewriteRule", HtaccessCovered, "request_headers"},
			{12, "RewriteRule", HtaccessCovered, "front_controller"},
		}},
		{"wordpress-subfolder.htaccess", htaccessSite{Domain: "example.com", Dir: "blog"}, []got{
			{8, "RewriteRule", HtaccessUnsupported, "front_controller"},
		}},
		{"wordpress-multisite.htaccess", root, []got{
			{2, "RewriteRule", HtaccessCovered, "request_headers"},
			{7, "RewriteRule", HtaccessUnsupported, "rewrite"},
			{12, "RewriteRule", HtaccessUnsupported, "rewrite"},
			{13, "RewriteRule", HtaccessUnsupported, "rewrite"},
			{14, "RewriteRule", HtaccessCovered, "front_controller"},
		}},
		{"laravel-public.htaccess", root, []got{
			{3, "Options", HtaccessCovered, "directory_listing"},
			{10, "RewriteRule", HtaccessCovered, "request_headers"},
			{14, "RewriteRule", HtaccessCovered, "request_headers"},
			{19, "RewriteRule", HtaccessUnsupported, "rewrite"},
			{24, "RewriteRule", HtaccessCovered, "front_controller"},
		}},
		{"cpanel-redirects.htaccess", root, []got{
			{5, "AddHandler", HtaccessManual, "php_version"},
			{12, "RewriteRule", HtaccessEquivalent, "redirect"},
			{16, "RewriteRule", HtaccessManual, "redirect"},
			{18, "Redirect", HtaccessEquivalent, "redirect"},
			{19, "RedirectMatch", HtaccessEquivalent, "redirect"},
			{20, "RedirectMatch", HtaccessManual, "redirect"},
		}},
		{"https-www.htaccess", root, []got{
			{3, "RewriteRule", HtaccessCovered, "https"},
			{6, "RewriteRule", HtaccessUnsupported, "canonical_name"},
		}},
		{"access.htaccess", root, []got{
			{1, "Options", HtaccessCovered, "directory_listing"},
			{2, "DirectoryIndex", HtaccessCovered, "directory_index"},
			{3, "ErrorDocument", HtaccessManual, "error_page"},
			{4, "AddDefaultCharset", HtaccessUnsupported, "charset"},
			{6, "<Files>", HtaccessCovered, "dotfiles"},
			{11, "<FilesMatch>", HtaccessUnsupported, "deny_path"},
			{17, "Deny", HtaccessEquivalent, "ip_rules"},
			{18, "Deny", HtaccessEquivalent, "ip_rules"},
			{21, "Header", HtaccessUnsupported, "headers"},
			{22, "Header", HtaccessUnsupported, "headers"},
			{27, "ExpiresByType", HtaccessUnsupported, "asset_cache"},
			{30, "php_value", HtaccessManual, "user_ini"},
			{31, "php_flag", HtaccessManual, "user_ini"},
			{33, "AuthType", HtaccessManual, "protected_directory"},
			{37, "SetHandler", HtaccessUnsupported, "handler"},
		}},
		{"w3tc.htaccess", root, []got{
			{1, "# BEGIN W3TC Browser Cache", HtaccessUnsupported, "cache_plugin"},
			{9, "# BEGIN WP Rocket v3.15", HtaccessUnsupported, "cache_plugin"},
			{19, "RewriteRule", HtaccessCovered, "front_controller"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			assert.Equal(t, tt.want, classifyFixture(t, tt.fixture, tt.site))
		})
	}
}

func TestClassifyHtaccessKeepsTheLineText(t *testing.T) {
	findings := classifyHtaccess(htaccessSite{Domain: "example.com"}, []byte("Header set X-A \"b\"\n"))
	require.Len(t, findings, 1)
	assert.Equal(t, `Header set X-A "b"`, findings[0].Text)
}

func TestClassifyHtaccessInheritedFileHasNoExactEquivalents(t *testing.T) {
	body := []byte("Redirect 301 /old https://example.com/new\nDeny from 192.0.2.1\n")
	findings := reduce(classifyHtaccess(htaccessSite{Domain: "example.com", Inherited: true}, body))
	assert.Equal(t, []got{
		{1, "Redirect", HtaccessManual, "redirect"},
		{2, "Deny", HtaccessManual, "ip_rules"},
	}, findings)
}

func TestClassifyHtaccessRedirectTargets(t *testing.T) {
	site := htaccessSite{Domain: "example.com", Dir: "docs"}
	tests := []struct {
		line   string
		status string
	}{
		{"Redirect 301 /a https://example.com/b", HtaccessEquivalent},
		{"Redirect /a /b", HtaccessEquivalent},
		{"Redirect gone /a", HtaccessUnsupported},
		{"Redirect 303 /a https://example.com/b", HtaccessManual},
		{"Redirect 301 /a?x https://example.com/b", HtaccessManual},
		{"Redirect 301 /a javascript:alert(1)", HtaccessManual},
		{"Redirect 301 /a https://example.com/${x}", HtaccessManual},
		{"Redirect 301 /.well-known/acme-challenge/x https://example.com/", HtaccessManual},
		{"RewriteRule ^old$ new [R=301,L]", HtaccessEquivalent},
		{"RewriteRule ^old$ https://example.com/$1 [R=301,L]", HtaccessManual},
		{"RewriteRule ^/old$ /new [R=301,L]", HtaccessUnsupported},
		{"RewriteRule ^old\\d$ /new [R=301,L]", HtaccessUnsupported},
		{"RewriteRule ^old$ /new [R=301,L,CO=a:b:c]", HtaccessUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			findings := classifyHtaccess(site, []byte(tt.line+"\n"))
			require.Len(t, findings, 1)
			assert.Equal(t, tt.status, findings[0].Status)
		})
	}
}

func TestClassifyHtaccessIPRules(t *testing.T) {
	tests := []struct {
		body string
		want []string
	}{
		{"Require not ip 192.0.2.1 2001:db8::/32\n", []string{HtaccessEquivalent}},
		{"Require ip 192.0.2.1\n", []string{HtaccessManual}},
		{"Deny from 192.0.2\n", []string{HtaccessManual}},
		{"Deny from example.net\n", []string{HtaccessManual}},
		{"Order Deny,Allow\nDeny from all\nAllow from 192.0.2.1\nDeny from 198.51.100.1\n",
			[]string{HtaccessUnsupported, HtaccessManual, HtaccessManual}},
	}
	for _, tt := range tests {
		t.Run(tt.body, func(t *testing.T) {
			var statuses []string
			for _, f := range classifyHtaccess(htaccessSite{Domain: "example.com"}, []byte(tt.body)) {
				statuses = append(statuses, f.Status)
			}
			assert.Equal(t, tt.want, statuses)
		})
	}
}

func TestClassifyHtaccessHostileInput(t *testing.T) {
	site := htaccessSite{Domain: "example.com"}

	t.Run("binary", func(t *testing.T) {
		assert.Equal(t, []got{{0, "", HtaccessUnsupported, "not_checked"}},
			reduce(classifyHtaccess(site, []byte("RewriteEngine On\x00\x01"))))
	})
	t.Run("invalid utf-8", func(t *testing.T) {
		assert.Equal(t, []got{{0, "", HtaccessUnsupported, "not_checked"}},
			reduce(classifyHtaccess(site, []byte("Header set X \"\xff\"\n"))))
	})
	t.Run("unbalanced sections", func(t *testing.T) {
		assert.Equal(t, []got{
			{1, "</IfModule>", HtaccessUnsupported, "syntax"},
			{2, "<IfModule>", HtaccessUnsupported, "syntax"},
		}, reduce(classifyHtaccess(site, []byte("</IfModule>\n<IfModule mod_rewrite.c>\nRewriteEngine On\n"))))
	})
	t.Run("crlf and byte order mark", func(t *testing.T) {
		body, err := os.ReadFile(filepath.Join("testdata", "htaccess", "wordpress.htaccess"))
		require.NoError(t, err)
		crlf := append([]byte("\xef\xbb\xbf"), []byte(strings.ReplaceAll(string(body), "\n", "\r\n"))...)
		assert.Equal(t, classifyFixture(t, "wordpress.htaccess", site), reduce(classifyHtaccess(site, crlf)))
	})
	t.Run("continued lines", func(t *testing.T) {
		assert.Equal(t, []got{{1, "Redirect", HtaccessEquivalent, "redirect"}},
			reduce(classifyHtaccess(site, []byte("Redirect 301 \\\n /a \\\n https://example.com/b\n"))))
	})
	t.Run("too many lines", func(t *testing.T) {
		body := strings.Repeat("RewriteEngine On\n", htaccessMaxLines+5)
		assert.Equal(t, []got{{htaccessMaxLines, "", HtaccessUnsupported, "not_checked"}},
			reduce(classifyHtaccess(site, []byte(body))))
	})
	t.Run("too many findings", func(t *testing.T) {
		var b strings.Builder
		for i := range htaccessMaxFindingsPerFile + 10 {
			fmt.Fprintf(&b, "Header set X-%d 1\n", i)
		}
		findings := classifyHtaccess(site, []byte(b.String()))
		require.Len(t, findings, htaccessMaxFindingsPerFile+1)
		assert.Equal(t, "not_checked", findings[htaccessMaxFindingsPerFile].Feature)
	})
	t.Run("long and control text is clipped", func(t *testing.T) {
		findings := classifyHtaccess(site, []byte("Header set X-A \""+strings.Repeat("é", 400)+"\"\tb\n"))
		require.Len(t, findings, 1)
		assert.LessOrEqual(t, len(findings[0].Text), htaccessMaxText+3)
		assert.True(t, strings.HasSuffix(findings[0].Text, "..."))
		assert.NotContains(t, findings[0].Text, "\t")
	})
	t.Run("deep nesting", func(t *testing.T) {
		body := strings.Repeat("<IfModule a>\n", 4000) + strings.Repeat("</IfModule>\n", 4000)
		assert.Empty(t, classifyHtaccess(site, []byte(body)))
	})
}

func TestHtaccessFeaturesHaveText(t *testing.T) {
	for _, f := range []string{"front_controller", "redirect", "not_checked", "cache_plugin"} {
		assert.NotEqual(t, f, HtaccessFeatureText(f))
	}
}
