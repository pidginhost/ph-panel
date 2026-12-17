package account

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAPITokenDomainScopeValidation(t *testing.T) {
	const domainID = "7484e4c2-7c10-4e79-94fa-f0cc04870c18"
	for _, tc := range []struct {
		scope string
		valid bool
	}{
		{"dns:domain:" + domainID, true},
		{"dns:domain:" + strings.ToUpper(domainID), true},
		{"dns:domain:" + strings.ReplaceAll(domainID, "-", ""), true},
		{"dns:domain:", false},
		{"dns:domain:not-a-uuid", false},
		{"dns:domain:*", false},
		{"dns:domainx:" + domainID, false},
		{"dns:read", true},
		{"sites:read", true},
		{"sites:deploy", true},
		{"sites:write", false},
		{"sites:domain:" + domainID, true},
		{"sites:domain:" + strings.ToUpper(domainID), true},
		{"sites:domain:", false},
		{"sites:domain:not-a-uuid", false},
		{"sites:domain:*", false},
		{"*", true},
		{"unknown:scope", false},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			assert.Equal(t, tc.valid, isValidScope(tc.scope))
		})
	}
}
