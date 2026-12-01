package account

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidatePHPIniValue(t *testing.T) {
	cases := []struct {
		key     string
		val     string
		wantErr string
	}{
		{"memory_limit", "256M", ""},
		{"memory_limit", "2G", ""},
		{"memory_limit", "4G", "exceeds_cap"},
		{"memory_limit", "2147483648", ""},
		{"memory_limit", "2147483649", "exceeds_cap"},
		{"memory_limit", "2097152K", ""},
		{"memory_limit", "2097153K", "exceeds_cap"},
		{"memory_limit", "18014398509481984G", "invalid_size"},
		{"memory_limit", "9223372036854775807G", "invalid_size"},
		{"post_max_size", "536870913", "exceeds_cap"},
		{"upload_max_filesize", "524289K", "exceeds_cap"},
		{"memory_limit", "twelve", "invalid_size"},
		{"max_execution_time", "30", ""},
		{"max_execution_time", "9999", "exceeds_cap"},
		{"max_execution_time", "abc", "invalid_int"},
		{"display_errors", "On", ""},
		{"display_errors", "Off", ""},
		{"display_errors", "yes", "invalid_bool"},
		{"date.timezone", "Europe/Bucharest", ""},
	}
	for _, c := range cases {
		setting, ok := phpIniWhitelist[c.key]
		if !ok {
			t.Fatalf("test data references unknown key %q", c.key)
		}
		got := validatePHPIniValue(setting, c.val)
		if got != c.wantErr {
			t.Errorf("validatePHPIniValue(%s=%q) = %q, want %q", c.key, c.val, got, c.wantErr)
		}
	}
}

func TestValidatePHPIniValueLength(t *testing.T) {
	for key, setting := range phpIniWhitelist {
		if setting.Kind != "size" && setting.Kind != "int" && setting.Kind != "duration_seconds" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			assert.Empty(t, validatePHPIniValue(setting, strings.Repeat("0", 127)+"1"))
			assert.Equal(t, "value_too_long", validatePHPIniValue(setting, strings.Repeat("0", 128)+"1"))
		})
	}
}

func TestParseSizeMB(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"256M", 256, true},
		{"2G", 2048, true},
		{"1024K", 1, true},
		{"1025K", 2, true},
		{"1048577", 2, true},
		{"18014398509481984G", 0, false},
		{"9223372036854775807G", 0, false},
		{"0", 0, true},
		{"hello", 0, false},
		{"-5M", 0, false},
	}
	for _, c := range cases {
		got, ok := parseSizeMB(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("parseSizeMB(%q) = (%d, %v), want (%d, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
