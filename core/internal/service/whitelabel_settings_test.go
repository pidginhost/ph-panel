package service

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeClientHostname(t *testing.T) {
	valid := map[string]string{
		"":                                   "",
		"   ":                                "",
		"panel.reseller.example":             "panel.reseller.example",
		"  Panel.Reseller.Example.":          "panel.reseller.example",
		"xn--bcher-kva.example":              "xn--bcher-kva.example",
		"a-b.c1.example":                     "a-b.c1.example",
		"123.example":                        "123.example",
		strings.Repeat("a", 63) + ".example": strings.Repeat("a", 63) + ".example",
	}
	for raw, want := range valid {
		got, err := NormalizeClientHostname(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeClientHostname(%q) = %q, %v; want %q, nil", raw, got, err, want)
		}
	}

	invalid := []string{
		".", "localhost", "example.", "https://panel.example", "panel.example:443", "panel.example/path",
		"panel example", "203.0.113.5", "2001:db8::1", "[2001:db8::1]", "example.123", "0x7f.0.0.1",
		"0x7f.0x1", "127.0.0.0x1", "example.0xabc", "127.0.0.0x",
		"-panel.example", "panel-.example", "a..example", "*.example", "under_score.example",
		"bücher.example", strings.Repeat("a", 64) + ".example",
		strings.Repeat("abcdefghi.", 25) + "example",
	}
	for _, raw := range invalid {
		if got, err := NormalizeClientHostname(raw); !errors.Is(err, ErrInvalidClientHostname) {
			t.Errorf("NormalizeClientHostname(%q) = %q, %v; want ErrInvalidClientHostname", raw, got, err)
		}
	}
}

func TestIsPanelHostname(t *testing.T) {
	panel := []string{"panel.example.test", "my.example.test"}
	tests := map[string]bool{
		"panel.example.test":        true,
		"portal.panel.example.test": true,
		"a.b.my.example.test":       true,
		"my.example.test":           true,
		"notpanel.example.test":     false,
		"example.test":              false,
		"panel.example.test.evil":   false,
		"brand.example.test":        false,
	}
	for host, want := range tests {
		if got := isPanelHostname(host, panel); got != want {
			t.Errorf("isPanelHostname(%q) = %v, want %v", host, got, want)
		}
	}
}

// A request for one of the panel's own hostnames never selects stored
// whitelabel settings, so the lookup does not reach the database.
func TestWhitelabelForHostSkipsPanelHostnames(t *testing.T) {
	s := &WhitelabelSettingsService{panelHosts: []string{"panel.example.test"}}
	for _, host := range []string{"panel.example.test", "PANEL.Example.Test.:443", "x.panel.example.test", "", ":443"} {
		got, err := s.ForHost(t.Context(), host)
		if err != nil || got != nil {
			t.Errorf("ForHost(%q) = %v, %v; want nil, nil", host, got, err)
		}
	}
}
