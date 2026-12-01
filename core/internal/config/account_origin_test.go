package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateAccountPublicURL(t *testing.T) {
	for _, origin := range []string{
		"", // An unset origin disables launches without preventing startup.
		"https://panel.example.test",
		"https://panel.example.test/",
		"http://localhost:7979",
		"https://[2001:db8::1]:8443/",
	} {
		t.Run("valid/"+origin, func(t *testing.T) {
			cfg := &Config{JWTSecret: "test-secret", AccountPublicURL: origin}
			require.NoError(t, cfg.Validate())
		})
	}

	for _, origin := range []string{
		"panel.example.test",
		"//panel.example.test",
		"/",
		" https://panel.example.test",
		"https://",
		"https://:443",
		"https://panel.example.test:invalid",
		"https://panel.example.test:65536",
		"https://user:password@panel.example.test",
		"https://panel.example.test/account",
		"https://panel.example.test/%2f",
		"https://panel.example.test?",
		"https://panel.example.test?from=account",
		"https://panel.example.test#",
		"https://panel.example.test/#/account",
		"https://panel\ufffd.example.test",
		"javascript:alert(1)",
		"ftp://panel.example.test",
	} {
		t.Run("invalid/"+origin, func(t *testing.T) {
			cfg := &Config{JWTSecret: "test-secret", AccountPublicURL: origin}
			err := cfg.Validate()
			require.ErrorContains(t, err, "PHPANEL_ACCOUNT_PUBLIC_URL")
			require.NotContains(t, err.Error(), "user:password", "configuration errors must not disclose URL credentials")
		})
	}
}

func TestAccountOriginUsesASCIIHostnameForAppLaunches(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://b\u00fccher.example.test/", "https://xn--bcher-kva.example.test"},
		{"https://b\u00fccher.example.test:8443/", "https://xn--bcher-kva.example.test:8443"},
		{"https://panel\u3002example.test", "https://panel.example.test"},
		{"https://[2001:db8::1]:8443/", "https://[2001:db8::1]:8443"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			cfg := &Config{AccountPublicURL: tc.raw}
			origin, err := cfg.AccountOrigin()
			require.NoError(t, err)
			require.Equal(t, tc.want, origin)
		})
	}
}
