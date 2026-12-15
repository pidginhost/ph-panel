package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadUploadOrigins(t *testing.T) {
	t.Setenv("PHPANEL_UPLOAD_ORIGINS", "")
	assert.Empty(t, Load().UploadOrigins, "no origin is listed by default")

	t.Setenv("PHPANEL_UPLOAD_ORIGINS", " https://billing.example.com , https://portal.example.net:8443,")
	assert.Equal(t, []string{"https://billing.example.com", "https://portal.example.net:8443"}, Load().UploadOrigins)
}

// Browsers send an origin as scheme, ASCII host and a port other than the
// scheme's own, so the list is kept in that form and compared exactly.
func TestAllowedUploadOrigins(t *testing.T) {
	cfg := &Config{JWTSecret: "test-secret", UploadOrigins: []string{
		"https://billing.example.com", "HTTPS://Portal.Example.NET:8443", "https://shop.example.org:443", "https://bücher.example",
	}}
	require.NoError(t, cfg.Validate())
	got, err := cfg.AllowedUploadOrigins()
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"https://billing.example.com":     true,
		"https://portal.example.net:8443": true,
		"https://shop.example.org":        true,
		"https://xn--bcher-kva.example":   true,
	}, got)

	none, err := (&Config{}).AllowedUploadOrigins()
	require.NoError(t, err)
	assert.Empty(t, none)
}

// A value that is not an exact origin, or plain http outside dev mode,
// stops the panel at start rather than letting a page in by accident.
func TestValidateUploadOrigins(t *testing.T) {
	for _, entry := range []string{
		"https://billing.example.com/upload",
		"https://billing.example.com/",
		"https://*.example.com",
		"*",
		"null",
		"http://billing.example.com",
		"billing.example.com",
		"ftp://billing.example.com",
		"https://user@billing.example.com",
		"https://billing.example.com?x=1",
		"https://billing.example.com#top",
		"https://billing.example.com:0",
		"https://",
	} {
		t.Run(entry, func(t *testing.T) {
			cfg := &Config{JWTSecret: "test-secret", UploadOrigins: []string{"https://ok.example.com", entry}}
			err := cfg.Validate()
			require.ErrorContains(t, err, "PHPANEL_UPLOAD_ORIGINS")
			assert.Contains(t, err.Error(), entry)
		})
	}

	dev := &Config{JWTSecret: "test-secret", DevMode: true, UploadOrigins: []string{"http://localhost:5173"}}
	require.NoError(t, dev.Validate(), "plain http is allowed in dev mode")
	got, err := dev.AllowedUploadOrigins()
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"http://localhost:5173": true}, got)
}
