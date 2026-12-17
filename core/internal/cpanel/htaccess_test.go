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
			{8, "RewriteRule", HtaccessEquivalent, "front_controller"},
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
			{12, "RewriteRule", HtaccessManual, "redirect"},
			{16, "RewriteRule", HtaccessManual, "redirect"},
			{18, "Redirect", HtaccessManual, "redirect"},
			{19, "RedirectMatch", HtaccessManual, "redirect"},
			{20, "RedirectMatch", HtaccessManual, "redirect"},
		}},
		{"https-www.htaccess", root, []got{
			{3, "RewriteRule", HtaccessCovered, "https"},
			{6, "RewriteRule", HtaccessEquivalent, "canonical_name"},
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
			{21, "Header", HtaccessEquivalent, "headers"},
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
		{"Redirect 301 /a https://example.com/b", HtaccessManual},
		{"Redirect /a /b", HtaccessManual},
		{"Redirect gone /a", HtaccessUnsupported},
		{"Redirect 303 /a https://example.com/b", HtaccessManual},
		{"Redirect 301 /a?x https://example.com/b", HtaccessManual},
		{"Redirect 301 /a javascript:alert(1)", HtaccessManual},
		{"Redirect 301 /a https://example.com/${x}", HtaccessManual},
		{"Redirect 301 /.well-known/acme-challenge/x https://example.com/", HtaccessManual},
		{"RewriteRule ^old$ new [R=301,L]", HtaccessManual},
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
		{"Require not ip 192.0.2.1 2001:db8::/32\n", []string{HtaccessManual}},
		{"<RequireAll>\nRequire all granted\nRequire not ip 192.0.2.1 2001:db8::/32\n</RequireAll>", []string{HtaccessEquivalent}},
		{"Order Deny,Allow\nDeny from 192.0.2.1\nAllow from all", []string{HtaccessManual}},
		{"Deny from 192.0.2.1\nAllow from 192.0.2.1", []string{HtaccessManual, HtaccessManual}},
		{"Deny from 2001:db8::1%zone", []string{HtaccessManual}},
		{"Deny from " + strings.Repeat("192.0.2.1 ", 201), []string{HtaccessManual}},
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
		assert.Equal(t, []got{{1, "Redirect", HtaccessManual, "redirect"}},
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
		require.Len(t, findings, htaccessMaxFindingsPerFile)
		assert.Equal(t, "not_checked", findings[htaccessMaxFindingsPerFile-1].Feature)
	})
	t.Run("long and control text is clipped", func(t *testing.T) {
		findings := classifyHtaccess(site, []byte("Header set X-A \""+strings.Repeat("é", 400)+"\"\tb\n"))
		require.Len(t, findings, 1)
		assert.LessOrEqual(t, len(findings[0].Text), htaccessMaxText)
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

func TestHtaccessRedirectSemantics(t *testing.T) {
	site := htaccessSite{Domain: "example.com"}
	for _, tt := range []struct{ body, want string }{
		{"RewriteRule ^old$ https://example.net/new [R=301,L,QSD]", HtaccessEquivalent},
		{"RewriteRule ^old$ https://example.net/new?a=b [R=307,L]", HtaccessEquivalent},
		{"RewriteRule ^old$ https://example.net/new [R=301,L]", HtaccessManual},
		{"RewriteRule ^old$ https://example.net/new?a=b [R,L,QSA]", HtaccessManual},
		{"RewriteRule ^old$ https://example.net/new?a=b [R,L,NC]", HtaccessManual},
		{"RewriteRule ^old$ https://example.net/new?a=b [R]", HtaccessManual},
		{"RewriteRule ^old$ javascript:old [R,L,QSD]", HtaccessManual},
		{"RewriteRule ^old$ /new [R,L,QSD]", HtaccessManual},
		{"RewriteRule ^old$ https://example.net/new?a=b [R,L,E=FOO:bar]", HtaccessUnsupported},
		{"RewriteRule ^old.html$ https://example.net/new?a=b [R,L]", HtaccessManual},
		{"RewriteRule ^old\\.html$ https://example.net/new?a=b [R,L]", HtaccessEquivalent},
		{"RewriteRule ^__phpanel_errors/404$ https://example.net/new?a=b [R,L]", HtaccessManual},
		{"RewriteRule ^old$ https://example.net/new?a=b R,L", HtaccessUnsupported},
		{"RewriteCond %{HTTP_HOST} ^www\\.example\\.com$\nRewriteRule ^old$ https://example.net/new?a=b [R,L]", HtaccessManual},
		{"<IfDefine DEBUG>\nRewriteRule ^old$ https://example.net/new?a=b [R,L]\n</IfDefine>", HtaccessManual},
		{"RewriteCond %{HTTPS} off\nRewriteRule ^(.*)$ https://%{HTTP_HOST}/$1 [R=302,L]", HtaccessUnsupported},
		{"RewriteCond %{HTTPS} off\nRewriteRule ^(.*)$ https://%{HTTP_HOST}%{REQUEST_URI}/extra [R=301,L]", HtaccessUnsupported},
		{"RewriteCond %{HTTPS} off\nRewriteRule ^(.*)$ https://%{HTTP_HOST}/$1 [R=301,L]", HtaccessCovered},
	} {
		t.Run(tt.body, func(t *testing.T) {
			f := classifyHtaccess(site, []byte(tt.body))
			require.Len(t, f, 1)
			assert.Equal(t, tt.want, f[0].Status)
		})
	}
}

func TestHtaccessCoverageRequiresMatchingBehaviour(t *testing.T) {
	for _, body := range []string{
		"DirectoryIndex index.html index.php", "DirectoryIndex index.php",
		"Options +Indexes +ExecCGI", "CGIPassAuth Off",
		"SetEnvIf Authorization . OTHER=1",
		"<Files .htaccess>\nRequire all granted\n</Files>",
		"<FilesMatch \"^\\.ht|backup\">\nRequire all denied\n</FilesMatch>",
		"<FilesMatch \"\\.html$\">\nRequire all denied\n</FilesMatch>",
		"RewriteCond %{REQUEST_FILENAME} -d\nRewriteRule ^ - [L]\nRewriteRule ^ index.php [L]",
		"RewriteCond %{REQUEST_FILENAME} !-f\nRewriteRule ^ index.php [QSD,L]",
	} {
		t.Run(body, func(t *testing.T) {
			f := classifyHtaccess(htaccessSite{}, []byte(body))
			require.NotEmpty(t, f)
			for _, r := range f {
				assert.Equal(t, HtaccessUnsupported, r.Status)
			}
		})
	}
}

func TestHtaccessBoundaries(t *testing.T) {
	site := htaccessSite{Domain: "example.com"}
	assert.Empty(t, classifyHtaccess(site, []byte(strings.Repeat("#\n", htaccessMaxLines))))
	lines, cut := htaccessLines([]byte("\\\nHeader set X-A b\n"))
	require.False(t, cut)
	require.Len(t, lines, 1)
	assert.Equal(t, 1, lines[0].n)
	f := classifyHtaccess(site, []byte(strings.Repeat("Header set X-A b\n", htaccessMaxFindingsPerFile)))
	require.Len(t, f, htaccessMaxFindingsPerFile)
	assert.Equal(t, "headers", f[len(f)-1].Feature)
	assert.Equal(t, "ab...", clipText("abééé", 5))
	assert.Equal(t, "a b c d", clipText("a\u009bb\u202ec\u2028d", 64))
	assert.Equal(t, "a", clipText("abc", 1))
	f = classifyHtaccess(site, []byte("# BEGIN W3TC\nDeny from all\n"))
	require.NotEmpty(t, f)
	assert.Equal(t, "deny_path", f[len(f)-1].Feature)
}

func TestHtaccessQuotedRequireIsNotAnIPList(t *testing.T) {
	f := classifyHtaccess(htaccessSite{}, []byte("Require \"not ip 192.0.2.1\""))
	require.Len(t, f, 1)
	assert.Equal(t, HtaccessUnsupported, f[0].Status)
}

func TestHtaccessOmitsPrivateValues(t *testing.T) {
	for _, line := range []string{
		"SetEnv NAME example-value",
		"RequestHeader set Authorization example-value",
		"Header set Set-Cookie example-value",
		"php_value custom.setting example-value",
		"RewriteRule ^ - [E=NAME:example-value]",
		"RewriteRule ^ - [E=NAME:example-value,F]",
		"RewriteRule ^ - [CO=NAME:example-value:example.com]",
		"Redirect /a https://example.com/?value=example-value",
		"ErrorDocument 404 https://example.com/?value=example-value",
		"Require expr example-value",
	} {
		f := classifyHtaccess(htaccessSite{}, []byte(line))
		require.Len(t, f, 1)
		assert.NotContains(t, f[0].Text, "example-value")
	}
}

func TestHtaccessUncertainRules(t *testing.T) {
	for _, body := range []string{
		"RewriteEngine Off\nRewriteRule ^old$ https://example.net/new [R,L,QSD]",
		"RewriteRule ^old$ https://example.net/new \"[R,L,QSD]",
		"Order Allow,Deny\nDeny from 192.0.2.1",
		"Deny from \"192.0.2.1",
		"<RequireAll>\nRequire all granted\nRequire not ip 192.0.2.1\n</RequireAll>\nRequire all granted",
		"RewriteCond %{REQUEST_FILENAME} !-f\nRewriteRule ^ index.php [L]",
		"RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule ^ index.php [L]\nRewriteEngine Off",
		"RewriteRule .* - [R=301,L,E=HTTP_AUTHORIZATION:%{HTTP:Authorization}]",
	} {
		t.Run(body, func(t *testing.T) {
			f := classifyHtaccess(htaccessSite{}, []byte(body))
			require.NotEmpty(t, f)
			for _, r := range f {
				assert.Contains(t, []string{HtaccessUnsupported, HtaccessManual}, r.Status)
			}
		})
	}
}

func TestHtaccessEquivalentsCarryTheirRow(t *testing.T) {
	root := htaccessSite{Domain: "example.com"}
	blog := htaccessSite{Domain: "example.com", Dir: "blog"}
	for _, tt := range []struct {
		name string
		site htaccessSite
		body string
		want *HtaccessRule
	}{
		{"redirect", blog, "RewriteRule ^old\\.html$ https://example.net/new [R=302,L,QSD]",
			&HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/blog/old.html", Value: "https://example.net/new", Status: 302}},
		{"ip deny", root, "Deny from 192.0.2.1 2001:db8::/32",
			&HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: []string{"192.0.2.1", "2001:db8::/32"}}},
		{"header always set", root, "<IfModule mod_headers.c>\nHeader always set X-Frame-Options \"SAMEORIGIN\"\n</IfModule>",
			&HtaccessRule{Kind: HtaccessRuleHeader, Path: "/*", Name: "X-Frame-Options", Value: "SAMEORIGIN"}},
		{"cache control in a folder", blog, "Header set Cache-Control \"max-age=60\"",
			&HtaccessRule{Kind: HtaccessRuleHeader, Path: "/blog/*", Name: "Cache-Control", Value: "max-age=60"}},
		{"subfolder front controller", blog, "RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . index.php [L]",
			&HtaccessRule{Kind: HtaccessRuleFrontController, Path: "/blog", Value: "/blog/index.php"}},
		{"www to bare", root, "RewriteCond %{HTTP_HOST} ^www\\.(.*)$ [NC]\nRewriteRule ^(.*)$ https://%1/$1 [R=301,L]",
			&HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: "apex"}},
		{"bare to www", root, "RewriteCond %{HTTP_HOST} !^www\\.\nRewriteRule ^(.*)$ https://www.%{HTTP_HOST}/$1 [R=301,L]",
			&HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: "www"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := classifyHtaccess(tt.site, []byte(tt.body))
			require.Len(t, f, 1)
			assert.Equal(t, HtaccessEquivalent, f[0].Status)
			assert.Equal(t, tt.want, f[0].Rule)
		})
	}
}

func TestHtaccessNearEquivalentsNeedTheOperator(t *testing.T) {
	root := htaccessSite{Domain: "example.com"}
	blog := htaccessSite{Domain: "example.com", Dir: "blog"}
	for _, tt := range []struct {
		name string
		site htaccessSite
		body string
		want string
	}{
		{"header only on success", root, "Header set X-Frame-Options DENY", HtaccessManual},
		{"header with a condition", root, "Header always set X-A b env=FOO", HtaccessManual},
		{"header with a format", root, "Header always set X-Time \"%t\"", HtaccessManual},
		{"private header", root, "Header always set X-Api-Key abc", HtaccessManual},
		{"header the server owns", root, "Header always set Set-Cookie a=b", HtaccessUnsupported},
		{"header removed", root, "Header unset ETag", HtaccessUnsupported},
		{"cache control on errors too", root, "Header always set Cache-Control no-store", HtaccessManual},
		{"header in an optional module", root, "<IfModule mod_foo.c>\nHeader always set X-A b\n</IfModule>", HtaccessManual},
		{"www over http", root, "RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule ^(.*)$ http://%1/$1 [R=301,L]", HtaccessManual},
		{"www with a temporary redirect", root, "RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule ^(.*)$ https://%1/$1 [R=302,L]", HtaccessManual},
		{"www in a folder", blog, "RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule ^(.*)$ https://%1/$1 [R=301,L]", HtaccessManual},
		{"www without a capture", root, "RewriteCond %{HTTP_HOST} ^www\\.\nRewriteRule ^(.*)$ https://%1/$1 [R=301,L]", HtaccessManual},
		{"front controller outside its folder", blog, "RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . /index.php [L]", HtaccessManual},
		{"redirect with a private query", root, "RewriteRule ^old$ https://example.net/new?token=abc [R=302,L]", HtaccessManual},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := classifyHtaccess(tt.site, []byte(tt.body))
			require.Len(t, f, 1)
			assert.Equal(t, tt.want, f[0].Status)
			assert.Nil(t, f[0].Rule)
		})
	}
}

func TestHtaccessInexactRulesHaveNoPayload(t *testing.T) {
	for _, body := range []string{
		"Header always set X-Test expr=dynamic",
		"Header always set X-Test \"\"",
		"Header always set X-Test \"token=example-value\"",
		"Header always set X-Test first\nHeader always set x-test last",
		"Header always set X-Test first\nHeader unset X-Test",
		"RewriteRule ^old$ https://example.net/:splat [R,L,QSD]",
		"RewriteRule ^" + strings.Repeat("a", 512) + "$ https://example.net/new [R,L,QSD]",
		"RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule ^(.+)$ https://%1/$1 [R=301,L]",
		"RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule . https://%1%{REQUEST_URI} [R=301,L]",
		"RewriteRule ^old$ - [L]\nRewriteRule ^old$ https://example.net/new [R,L,QSD]",
	} {
		findings := classifyHtaccess(htaccessSite{Domain: "example.com"}, []byte(body))
		require.NotEmpty(t, findings)
		for _, f := range findings {
			assert.NotEqual(t, HtaccessEquivalent, f.Status, body)
			assert.Nil(t, f.Rule, body)
		}
	}
	body := "RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . index.php"
	f := classifyHtaccess(htaccessSite{Domain: "example.com", Dir: "blog"}, []byte(body))
	require.Len(t, f, 1)
	assert.Nil(t, f[0].Rule)
}

func TestHtaccessConditionalAndOrderedRules(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"earlier index exception", "RewriteRule ^index\\.php$ - [L]\nRewriteRule ^index\\.php$ https://example.net/ [R,L,QSD]"},
		{"file exception", "RewriteCond %{REQUEST_FILENAME} -f [OR]\nRewriteCond %{REQUEST_FILENAME} -d\nRewriteRule ^ - [L]\nRewriteRule ^old$ https://example.net/ [R,L,QSD]"},
		{"conditional pass through", "<IfDefine DEBUG>\nRewriteCond %{REQUEST_FILENAME} -f [OR]\nRewriteCond %{REQUEST_FILENAME} -d\nRewriteRule ^ - [L]\n</IfDefine>\nRewriteRule . index.php [L]"},
		{"conditional engine", "RewriteEngine Off\n<IfDefine DEBUG>\nRewriteEngine On\n</IfDefine>\nRewriteRule ^old$ https://example.net/ [R,L,QSD]"},
		{"invalid condition", "RewriteCond \"unclosed\nRewriteRule ^old$ https://example.net/ [R,L,QSD]"},
		{"conditional access", "Order Allow,Deny\n<IfDefine DEBUG>\nAllow from all\n</IfDefine>\nDeny from 192.0.2.1"},
		{"conditional header override", "Header always set X-Example one\n<Files index.php>\nHeader always unset X-Example\n</Files>"},
		{"conditional Require override", "<RequireAll>\nRequire all granted\nRequire not ip 192.0.2.1\n</RequireAll>\n<IfModule mod_rewrite.c>\nRequire all granted\n</IfModule>"},
		{"conflicting names", "RewriteCond %{HTTP_HOST} ^www\\.(.*)$\nRewriteRule ^(.*)$ https://%1/$1 [R=301,L]\nRewriteCond %{HTTP_HOST} !^www\\.\nRewriteRule ^(.*)$ https://www.%{HTTP_HOST}/$1 [R=301,L]"},
		{"earlier header pass", "RewriteRule ^ - [E=HTTP_ACCEPT:%{HTTP:Accept},L]\nRewriteRule ^old$ https://example.net/ [R,L,QSD]"},
		{"oversized target", "RewriteRule ^old$ https://example.net/" + strings.Repeat("x", 4100) + " [R,L,QSD]"},
		{"same address", "RewriteRule ^old$ https://example.com/old [R,L,QSD]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := htaccessSite{Domain: "example.com"}
			if tc.name == "conditional pass through" {
				site.Dir = "blog"
			}
			findings := classifyHtaccess(site, []byte(tc.body))
			require.NotEmpty(t, findings)
			for _, f := range findings {
				assert.NotEqual(t, HtaccessEquivalent, f.Status)
				assert.Nil(t, f.Rule)
			}
		})
	}
}
