package models

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckSiteRulePath(t *testing.T) {
	for _, p := range []string{"/", "/a", "/blog/*", "/*", "/café.txt", "/a-b_c~d!&'()+,;=:@"} {
		assert.Empty(t, CheckSiteRulePath(p), p)
	}
	for _, p := range []string{"", "a", "/a*", "/a/*/b", "/a//b", "/a/./b", "/a/../b", "/a%20", "/a b", "/a\tb", "/a$b", "/a#b", "/a?b", "/a\\b",
		"/.well-known/acme-challenge/x", "/.well-known/acme-challenge/*", "/__phpanel_errors/*", "/" + strings.Repeat("a", 512)} {
		assert.NotEmpty(t, CheckSiteRulePath(p), p)
	}
}

func TestIsRuleRedirect(t *testing.T) {
	assert.True(t, IsRuleRedirect("/a/*", "https://example.org/"))
	assert.True(t, IsRuleRedirect("/a", "/b"))
	assert.True(t, IsRuleRedirect("/a", "https://example.org/:splat"))
	assert.False(t, IsRuleRedirect("/a", "https://example.org/b"))
}

func TestCheckRuleRedirect(t *testing.T) {
	ok := []struct{ from, to string }{
		{"/docs/*", "/manual/:splat"},
		{"/docs/*", "https://example.org/manual/:splat?x=1#top"},
		{"/old", "/new"},
		{"/en/*", "/:splat"},
		{"/a", "/b%20c"},
	}
	for _, tt := range ok {
		assert.Empty(t, CheckRuleRedirect(tt.from, tt.to, false), "%s -> %s", tt.from, tt.to)
	}
	bad := []struct {
		from, to string
		preserve bool
	}{
		{"/docs/*", "/manual/:splat", true},
		{"/a", "/b/:splat", false},
		{"/a/*", "/a/b", false},
		{"/a/*", "/a", false},
		{"/a", "/a", false},
		{"/a", "//evil.example/", false},
		{"/a", "/\\evil.example/", false},
		{"/a", "javascript:alert(1)", false},
		{"/a", "https://user@example.org/", false},
		{"/a/*", "https://:splat.example.org/", false},
		{"/a", "/b c", false},
		{"/a", "/b$c", false},
		{"/a", "/b%zz", false},
		{"/a", "", false},
		{"/a*", "/b", false},
	}
	for _, tt := range bad {
		assert.NotEmpty(t, CheckRuleRedirect(tt.from, tt.to, tt.preserve), "%s -> %s", tt.from, tt.to)
	}
}

func TestCheckSiteHeader(t *testing.T) {
	assert.Empty(t, CheckSiteHeader("X-Frame-Options", "SAMEORIGIN"))
	assert.Empty(t, CheckSiteHeader("Content-Security-Policy", `default-src 'self'; img-src "x" $y`))
	for _, h := range [][2]string{{"", "a"}, {"X A", "a"}, {"X_A", "a"}, {"set-cookie", "a"}, {"Content-Type", "a"}, {"X-A", "a\nb"}, {"X-A", "é"}, {"X-A", strings.Repeat("a", 2001)}, {strings.Repeat("a", 101), "a"}} {
		assert.NotEmpty(t, CheckSiteHeader(h[0], h[1]), "%q", h)
	}
}

func TestCheckFrontController(t *testing.T) {
	assert.Empty(t, CheckFrontController("/blog", "/blog/index.php"))
	assert.Empty(t, CheckFrontController("/", "/app.php"))
	for _, fc := range [][2]string{{"/blog/*", "/index.php"}, {"/blog", "/index.html"}, {"blog", "/index.php"}, {"/blog", "index.php"}, {"/.git", "/index.php"}, {"/a/../b", "/index.php"}, {"/a;b", "/index.php"}, {"/café", "/index.php"}, {"/__phpanel_errors", "/index.php"}, {"/a//b", "/index.php"}} {
		assert.NotEmpty(t, CheckFrontController(fc[0], fc[1]), "%q", fc)
	}
}

func TestFrontControllerInsideProtected(t *testing.T) {
	protected := []ProtectedDirectory{{Path: "/members"}}
	assert.True(t, FrontControllerInsideProtected("/members", protected))
	assert.True(t, FrontControllerInsideProtected("/members/blog", protected))
	assert.False(t, FrontControllerInsideProtected("/membership", protected))
	assert.False(t, FrontControllerInsideProtected("/", protected), "the site's own script is not a location")
	assert.False(t, FrontControllerInsideProtected("/blog", []ProtectedDirectory{{Path: "/"}}), "whole-site protection is server-wide")
}

func TestSiteRuleLimit(t *testing.T) {
	header := func(path, name string) DomainSiteRule {
		return DomainSiteRule{Kind: SiteRuleHeader, Path: path, Name: name}
	}
	var existing []DomainSiteRule
	for i := 0; i < DomainMaxHeadersPerPath; i++ {
		existing = append(existing, header("/*", fmt.Sprintf("X-%d", i)))
	}
	assert.Equal(t, "site_rules_limit_reached", SiteRuleLimit(existing, &DomainSiteRule{Kind: SiteRuleHeader, Path: "/*", Name: "X-New"}))
	assert.Empty(t, SiteRuleLimit(existing, &DomainSiteRule{Kind: SiteRuleHeader, Path: "/media/*", Name: "X-1"}))
	assert.Empty(t, SiteRuleLimit(existing, &DomainSiteRule{Kind: SiteRuleDeny, Path: "/a"}), "other kinds do not count")

	var names []DomainSiteRule
	for i := 0; i < DomainMaxHeaderNames; i++ {
		names = append(names, header(fmt.Sprintf("/p%d/*", i), fmt.Sprintf("X-%d", i)))
	}
	assert.Equal(t, "site_rules_limit_reached", SiteRuleLimit(names, &DomainSiteRule{Kind: SiteRuleHeader, Path: "/p0/*", Name: "X-Other"}))
	assert.Empty(t, SiteRuleLimit(names, &DomainSiteRule{Kind: SiteRuleHeader, Path: "/p0/*", Name: "x-1"}), "a name already used is not new")
	assert.Empty(t, SiteRuleLimit(names, &DomainSiteRule{Kind: SiteRuleHeader, Path: "/p0/*", Name: "Cache-Control"}))

	var deny []DomainSiteRule
	for i := 0; i < DomainMaxDenyPaths; i++ {
		deny = append(deny, DomainSiteRule{Kind: SiteRuleDeny, Path: fmt.Sprintf("/d%d", i)})
	}
	assert.Equal(t, "site_rules_limit_reached", SiteRuleLimit(deny, &DomainSiteRule{Kind: SiteRuleDeny, Path: "/x"}))
}

func TestSiteRulesRenderedLimits(t *testing.T) {
	assert.Empty(t, CheckSiteHeader("X-Test", strings.Repeat("a", 2000)))
	assert.Empty(t, CheckSiteHeader("X-Test", strings.Repeat("$", 333)))
	assert.Equal(t, "site_rule_invalid_header_value", CheckSiteHeader("X-Test", strings.Repeat("$", 334)))
	assert.Equal(t, "site_rule_invalid_header_value", CheckSiteHeader("X-Test", strings.Repeat("\\", 2000)))
	assert.Equal(t, "invalid_redirect_source_path", CheckRuleRedirect("/"+strings.Repeat("!", 400)+"/*", "/new", false))
	assert.Equal(t, "invalid_redirect_target_url", CheckRuleRedirect("/old", "/"+strings.Repeat("[", 667), false))
	assert.Equal(t, "redirect_loops", CheckRuleRedirect("/old", "/new/../old", false))
	assert.Equal(t, "redirect_loops", CheckRuleRedirect("/old/*", "/new/%2e%2e/old/:splat", false))
}

func TestSiteRuleNormalizationBeforeValidation(t *testing.T) {
	for _, folder := range []string{"//", "/blog//", "/blog///"} {
		assert.Equal(t, "site_rule_invalid_path", CheckFrontController(NormalizeFrontControllerPath(folder), "/index.php"), folder)
	}
	for _, target := range []string{"/old/../new", "/old/%2e%2e/new/:splat", "/old/../new?x=1"} {
		assert.Equal(t, "redirect_loops", CheckRuleRedirect("/old/*", target, false), target)
	}
}
