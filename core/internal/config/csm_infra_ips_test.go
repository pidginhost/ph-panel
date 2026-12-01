package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCSMInfraIPs(t *testing.T) {
	for value, want := range map[string][]string{
		"":                               nil,
		"203.0.113.7":                    {"203.0.113.7"},
		" 203.0.113.7 , 2001:db8::/48 ,": {"203.0.113.7", "2001:db8::/48"},
	} {
		t.Setenv("PHPANEL_CSM_INFRA_IPS", value)
		assert.Equal(t, want, Load().CSMInfraIPs, "PHPANEL_CSM_INFRA_IPS=%q", value)
	}
}

// The agent refuses to bootstrap CSM with an entry CSM cannot use, so the
// panel refuses to start with one rather than ship it in every install script.
func TestValidateCSMInfraIPs(t *testing.T) {
	valid := []string{
		"203.0.113.7", "198.51.100.0/24", "2001:db8::7", "2001:db8::/48",
		"::ffff:203.0.113.7", "::ffff:203.0.113.7/128", "::ffff:198.51.100.0/120", "::ffff:128.0.0.0/97",
	}
	cfg := &Config{JWTSecret: "test-secret", CSMInfraIPs: valid}
	require.NoError(t, cfg.Validate())

	for _, entry := range []string{
		"panel.example.com", "203.0.113.0/33", "0.0.0.0/0", "::/0", "203.0.113.7/0", "fe80::1%eth0", "203.0.113.7'",
		"::ffff:0.0.0.0/96", "::ffff:203.0.113.7/96", "::ffff:0:0/96", "::ffff:203.0.113.7/95",
	} {
		t.Run(entry, func(t *testing.T) {
			cfg := &Config{JWTSecret: "test-secret", CSMInfraIPs: []string{"203.0.113.7", entry}}
			err := cfg.Validate()
			require.ErrorContains(t, err, "PHPANEL_CSM_INFRA_IPS")
			assert.Contains(t, err.Error(), entry)
		})
	}
}
