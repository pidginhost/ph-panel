package models_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestValidEmailLocalPartAcceptsSupportedDotAtoms(t *testing.T) {
	for _, local := range []string{
		"info",
		"First.Last",
		"first.last+tag",
		"a_b-c=d",
		"x",
		strings.Repeat("a", 64),
	} {
		assert.True(t, models.ValidEmailLocalPart(local), "want %q accepted", local)
	}
}

// The local part ends up in Postfix maps, a Dovecot passwd-file, a mailbox
// path, and rspamd's UCL config on the node. Characters with meaning in
// any of those, whitespace, and control characters are refused.
func TestValidEmailLocalPartRejectsUnsupportedSyntax(t *testing.T) {
	for _, local := range []string{
		"",
		"a b",
		" a",
		"a\n",
		"a\r\nb",
		"a\tb",
		"a\x00b",
		`a"b`,
		`"quoted"`,
		"o'brien",
		"a,b",
		"a%b",
		"a!b",
		"#a",
		"a/b",
		`a\b`,
		"a$b",
		"a{b}",
		"a|b",
		"a`b",
		"a&b",
		"a*b",
		"a?b",
		"a^b",
		"a~b",
		"a@b",
		"a:b",
		"a;b",
		"café",
		".a",
		"a.",
		"a..b",
		strings.Repeat("a", 65),
	} {
		assert.False(t, models.ValidEmailLocalPart(local), "want %q rejected", local)
	}
}

func TestValidEmailDomainRequiresMultiLabelHostName(t *testing.T) {
	for _, domain := range []string{"example.com", "mail.example.co.uk", "xn--bcher-kva.example", "a-b.example"} {
		assert.True(t, models.ValidEmailDomain(domain), "want %q accepted", domain)
	}
	for _, domain := range []string{
		"",
		"localhost",
		"Example.com",
		"example..com",
		".example.com",
		"example.com.",
		"-bad.example",
		"bad-.example",
		"bad_host.example",
		"[192.0.2.1]",
		"example.com\n",
		"exa mple.com",
		strings.Repeat("a", 64) + ".example",
	} {
		assert.False(t, models.ValidEmailDomain(domain), "want %q rejected", domain)
	}
}

func TestParseEmailAddress(t *testing.T) {
	local, domain, ok := models.ParseEmailAddress("First.Last@Example.COM")
	assert.True(t, ok)
	assert.Equal(t, "First.Last", local, "the local part keeps its case")
	assert.Equal(t, "example.com", domain, "the domain is canonical lower-case")

	for _, addr := range []string{
		"",
		"noatsign",
		"@example.com",
		"alice@",
		"alice@localhost",
		"a@b@example.com",
		"alice@example.com\nceo@victim.example",
		"alice@example.com ceo@victim.example",
		"alice@example.com,ceo@victim.example",
		" alice@example.com",
		"alice@example.com\r\n",
		`"a b"@example.com`,
		strings.Repeat("a", 60) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 63) + ".example",
	} {
		_, _, ok := models.ParseEmailAddress(addr)
		assert.False(t, ok, "want %q rejected", addr)
	}
}
