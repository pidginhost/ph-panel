package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestValidDirectoryIndexMode(t *testing.T) {
	for _, m := range []string{"default", "enabled", "disabled", "DEFAULT", " enabled "} {
		assert.True(t, models.ValidDirectoryIndexMode(m), m)
	}
	for _, m := range []string{"", "on", "off", "bogus"} {
		assert.False(t, models.ValidDirectoryIndexMode(m), m)
	}
}

func TestNormalizeDirectoryIndexMode(t *testing.T) {
	assert.Equal(t, "default", models.NormalizeDirectoryIndexMode(""))
	assert.Equal(t, "default", models.NormalizeDirectoryIndexMode("garbage"))
	assert.Equal(t, "enabled", models.NormalizeDirectoryIndexMode(" Enabled "))
	assert.Equal(t, "disabled", models.NormalizeDirectoryIndexMode("DISABLED"))
}

func TestValidHotlinkExtension(t *testing.T) {
	for _, e := range []string{"jpg", "png", "mp4", "webp", "woff2"} {
		assert.True(t, models.ValidHotlinkExtension(e), e)
	}
	// Executable extensions are refused (would shadow the FastCGI handler).
	for _, e := range []string{"php", "phtml", "cgi", "py", "sh", "aspx", "jsp"} {
		assert.False(t, models.ValidHotlinkExtension(e), e)
	}
	// Non-alphanumeric / overlong are refused (regex-injection guard).
	for _, e := range []string{"", "jp.g", "jp*g", "a/b", "thisextensioniswaytoolong"} {
		assert.False(t, models.ValidHotlinkExtension(e), e)
	}
}

func TestValidHotlinkHost(t *testing.T) {
	// Valid: bare hosts + a single prefix/suffix wildcard. Must match the
	// agent's validateRefererHost exactly.
	for _, h := range []string{"cdn.example.com", "example.com", "*.example.com", "assets.example.*", "a-b.example.io"} {
		assert.True(t, models.ValidHotlinkHost(h), h)
	}
	// Invalid: bad chars, bad wildcards, malformed labels — the agent
	// would reject these, so the panel must too.
	for _, h := range []string{
		"", "ex ample.com", "ex;ample.com", "host/path", "http://x.com", "a$b",
		"*", "www.*.example.com", "*.*.com", "example..com", "-example.com", "example-.com", ".example.com",
	} {
		assert.False(t, models.ValidHotlinkHost(h), h)
	}
}

func TestValidHotlinkRedirectURL(t *testing.T) {
	for _, u := range []string{"", "https://x.com/none.png", "http://x.com/a"} {
		assert.True(t, models.ValidHotlinkRedirectURL(u), u)
	}
	for _, u := range []string{
		"javascript:alert(1)", "ftp://x.com/a", "/relative", "https://x.com/a b", "https://x.com/a;b",
		"https://x.com/a#fragment", "https://x.com/a'quote", `https://x.com/a"quote`,
	} {
		assert.False(t, models.ValidHotlinkRedirectURL(u), u)
	}
}

func TestValidIPOrCIDR(t *testing.T) {
	for _, v := range []string{"203.0.113.7", "198.51.100.0/24", "2001:db8::1", "2001:db8::/32", " 10.0.0.1 "} {
		assert.True(t, models.ValidIPOrCIDR(v), v)
	}
	for _, v := range []string{"", "not-an-ip", "999.0.0.1", "203.0.113.7; rm -rf /", "10.0.0.0/99"} {
		assert.False(t, models.ValidIPOrCIDR(v), v)
	}
}

func TestValidDomainIPRuleAction(t *testing.T) {
	assert.True(t, models.ValidDomainIPRuleAction("allow"))
	assert.True(t, models.ValidDomainIPRuleAction("DENY"))
	assert.False(t, models.ValidDomainIPRuleAction("drop"))
	assert.False(t, models.ValidDomainIPRuleAction(""))
}

func TestValidDirectoryIndexRuleMode(t *testing.T) {
	for _, m := range []string{"enabled", "disabled", "ENABLED", " disabled "} {
		assert.True(t, models.ValidDirectoryIndexRuleMode(m), m)
	}
	// "default" is valid for the whole-site mode but not for a per-directory
	// rule (a rule must turn listing on or off).
	for _, m := range []string{"", "default", "on", "off", "bogus"} {
		assert.False(t, models.ValidDirectoryIndexRuleMode(m), m)
	}
}

func TestNormalizeDirectoryIndexRulePath(t *testing.T) {
	// Accepted: canonicalised to a leading-slash path with no trailing slash.
	accepted := map[string]string{
		"/downloads":   "/downloads",
		"downloads":    "/downloads",
		"/downloads/":  "/downloads",
		"/a/b/c":       "/a/b/c",
		"/Mixed/Case":  "/Mixed/Case",
		"/.well-known": "/.well-known",
	}
	for in, want := range accepted {
		got, ok := models.NormalizeDirectoryIndexRulePath(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	// Rejected: must match what the agent's normalizeProtectedLocation plus
	// the reserved-path and unsafe-character guards reject, so the panel
	// never stores a rule the agent would refuse to render.
	for _, in := range []string{
		"", "/", "/..", "/a/../b", "/../etc", "/foo..bar", "/.../x",
		"/.well-known/acme-challenge", "/.well-known/acme-challenge/x",
		"/__phpanel_errors", "/__phpanel_errors/x",
		"/a;deny", "/a b", "/a{}", "/a$x", "/a#frag", "/a?q", "/a'q", "/a\"q",
	} {
		_, ok := models.NormalizeDirectoryIndexRulePath(in)
		assert.False(t, ok, in)
	}
}
