package service_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The cases are the agent's (TestValidateRecordsCAA in the agent's
// internal/provisioner/dns/knot/records_caa_test.go). Keep the two tables
// in step: a record the panel accepts and the agent refuses fails the
// domain's whole DNS sync on the node.
func TestValidateCAA(t *testing.T) {
	valid := []string{
		`0 issue "letsencrypt.org"`,
		`0 issue letsencrypt.org`,
		`00 issue "letsencrypt.org"`,
		"0 \t issue   \"letsencrypt.org\"  ",
		`128 iodef "mailto:security@example.com"`,
		`0 issuewild ";"`,
		`0 issue ""`,
		`0 ISSUE "LetsEncrypt.org"`,
		`0 issue "ca.example.net; account=123"`,
		`0 issue "quote\"inside"`,
		`0 issue x\"y`,
		`0 issue a\;b\(c\)\ d`,
		`0 issue "a\qb"`,
		`0 issue "caf\195\169.example"`,
		`0 issue "café.example"`,
		"0 issue \"tab\tinside\"",
		`0 issue "` + strings.Repeat("v", 300) + `"`,
		`0 abcdefghijklmno "x"`,
	}
	for _, data := range valid {
		t.Run("valid "+data, func(t *testing.T) {
			assert.NoError(t, service.ValidateCAA(data))
		})
	}

	invalid := map[string]string{
		"flags out of range":        `256 issue "x"`,
		"negative flags":            `-1 issue "x"`,
		"hex flags":                 `0x1 issue "x"`,
		"no flags":                  `issue "x"`,
		"no value":                  `0 issue`,
		"no tag":                    `0`,
		"tag with a hyphen":         `0 is-sue "x"`,
		"tag over 15 characters":    `0 abcdefghijklmnop "x"`,
		"quoted tag":                `0 "issue" "x"`,
		"unquoted value with space": `0 issue a b`,
		"text after the value":      `0 issue "a" b`,
		"unterminated value":        `0 issue "unterminated`,
		"escaped closing quote":     `0 issue "x\"`,
		"line break":                "0 issue \"line\nbreak\"",
		"carriage return":           "0 issue \"x\"\r",
		"control character":         "0 issue \"bell\x07\"",
		"escape out of range":       `0 issue "x\256"`,
		"short escape":              `0 issue "x\25"`,
		"backslash at the end":      `0 issue x\`,
		"unquoted semicolon":        `0 issue x;y`,
		"comment":                   `0 issue x.example ; note`,
		"unquoted parenthesis":      `0 issue (x.example)`,
		"unquoted quote":            `0 issue x"y`,
	}
	for name, data := range invalid {
		t.Run("invalid "+name, func(t *testing.T) {
			require.Error(t, service.ValidateCAA(data))
		})
	}
}
