package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

func TestPrintCpanelPlanListsHtaccessFindings(t *testing.T) {
	plan := &cpanel.MigrationPlan{
		Username:   "bob",
		MainDomain: "example.com",
		Htaccess: []cpanel.HtaccessFinding{
			{Domain: "example.com", File: "public_html/.htaccess", Line: 3, Directive: "Redirect", Status: cpanel.HtaccessEquivalent, Feature: "redirect"},
			{Domain: "example.com", File: "public_html/big/.htaccess", Status: cpanel.HtaccessUnsupported, Feature: "not_checked"},
		},
	}
	out := captureStdout(t, func() error { printCpanelPlan(plan); return nil })
	assert.Contains(t, out, ".htaccess rules (2):")
	assert.Contains(t, out, "public_html/.htaccess:3")
	assert.Contains(t, out, "redirect on the domain page")
	assert.Contains(t, out, "the file was not checked")
}
