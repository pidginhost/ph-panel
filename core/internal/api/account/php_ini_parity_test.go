package account

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// agentPHPIniKinds is the agent's phpIniOverrides allowlist
// (internal/provisioner/runtime/php_ini.go in phpanel-server-agent), keyed by
// directive, with the agent's value syntax. The panel must offer exactly
// these directives: one the agent does not know fails the tenant's whole
// provisioning pass.
var agentPHPIniKinds = map[string]string{
	"memory_limit":           "size",
	"post_max_size":          "size",
	"upload_max_filesize":    "size",
	"max_execution_time":     "integer",
	"max_input_time":         "integer",
	"max_file_uploads":       "integer",
	"max_input_vars":         "integer",
	"error_reporting":        "integer",
	"default_socket_timeout": "integer",
	"session.gc_maxlifetime": "integer",
	"display_errors":         "bool",
	"date.timezone":          "timezone",
}

func TestPHPIniWhitelistMatchesAgentAllowlist(t *testing.T) {
	panelKeys := slices.Sorted(maps.Keys(phpIniWhitelist))
	agentKeys := slices.Sorted(maps.Keys(agentPHPIniKinds))
	if !slices.Equal(panelKeys, agentKeys) {
		t.Fatalf("panel php.ini whitelist %v differs from the agent allowlist %v", panelKeys, agentKeys)
	}
	for key, setting := range phpIniWhitelist {
		want := agentPHPIniKinds[key]
		got := setting.Kind
		if got == "duration_seconds" || got == "int" {
			got = "integer"
		}
		if got != want {
			t.Errorf("%s: panel kind %q, agent kind %q", key, setting.Kind, want)
		}
	}
}

func TestValidatePHPIniValueTimezone(t *testing.T) {
	setting := phpIniWhitelist["date.timezone"]
	for _, ok := range []string{
		"UTC",
		"Europe/Bucharest",
		"America/Argentina/Buenos_Aires",
		"America/Port-au-Prince",
		"Etc/GMT+3",
		"Etc/GMT-14",
		"x" + strings.Repeat("y", 127),
	} {
		if got := validatePHPIniValue(setting, ok); got != "" {
			t.Errorf("date.timezone=%q: got %q, want accepted", ok, got)
		}
	}
	for _, bad := range []string{
		"Europe/Bucharest\nlisten = /tmp/x",
		"UTC\r",
		"UTC\x00",
		"UTC;",
		"UTC ; comment",
		"[www]",
		"a b",
		"${HOME}",
		`"UTC"`,
		"'UTC'",
		"UTC=1",
		"UTC&1",
		"~UTC",
		"1UTC",
		"/UTC",
		"Europe\\Bucharest",
	} {
		if got := validatePHPIniValue(setting, bad); got != "invalid_timezone" {
			t.Errorf("date.timezone=%q: got %q, want invalid_timezone", bad, got)
		}
	}
	if got := validatePHPIniValue(setting, "x"+strings.Repeat("y", 128)); got != "value_too_long" {
		t.Errorf("129-character timezone: got %q, want value_too_long", got)
	}
}

// Every accepted override lands in the php-fpm pool file as a
// php_admin_value line. A value that could end the line, open a section,
// start a comment, or quote or expand anything must be refused for every
// directive, whatever its kind.
func TestValidatePHPIniValueRefusesPoolSyntax(t *testing.T) {
	for key, setting := range phpIniWhitelist {
		for _, suffix := range []string{"\n", "\r", "\x00", ";", "[", "]", "=", "\"", "'", "${X}", " x", "&1", "|1", "~"} {
			val := sampleIniValue(key) + suffix
			if got := validatePHPIniValue(setting, val); got == "" {
				t.Errorf("%s=%q: accepted, want refused", key, val)
			}
		}
	}
}

func sampleIniValue(key string) string {
	switch agentPHPIniKinds[key] {
	case "size":
		return "64M"
	case "bool":
		return "On"
	case "timezone":
		return "UTC"
	default:
		return "30"
	}
}
