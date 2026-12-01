package models

import "testing"

func TestNormalizeMTASTSMode(t *testing.T) {
	cases := map[string]string{
		"enforce":   MTASTSModeEnforce,
		"EnForce":   MTASTSModeEnforce,
		" testing ": MTASTSModeTesting,
		"none":      MTASTSModeNone,
		"":          MTASTSModeNone,
		"bad":       MTASTSModeNone,
	}
	for in, want := range cases {
		if got := NormalizeMTASTSMode(in); got != want {
			t.Errorf("NormalizeMTASTSMode(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestValidMTASTSMode(t *testing.T) {
	for _, mode := range []string{"none", "testing", "enforce", " Testing "} {
		if !ValidMTASTSMode(mode) {
			t.Errorf("ValidMTASTSMode(%q)=false, want true", mode)
		}
	}
	for _, mode := range []string{"", "invalid", "test"} {
		if ValidMTASTSMode(mode) {
			t.Errorf("ValidMTASTSMode(%q)=true, want false", mode)
		}
	}
}
