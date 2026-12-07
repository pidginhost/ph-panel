package config

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

func TestLoadOTLPTracingConfig(t *testing.T) {
	t.Setenv("PHPANEL_OTLP_ENDPOINT", "http://collector:4317")
	t.Setenv("PHPANEL_OTLP_INSECURE", "true")
	t.Setenv("PHPANEL_OTLP_SERVICE_NAME", "custom-panel")

	cfg := Load()

	if cfg.OTLPEndpoint != "http://collector:4317" {
		t.Fatalf("OTLPEndpoint = %q", cfg.OTLPEndpoint)
	}
	if !cfg.OTLPInsecure {
		t.Fatal("OTLPInsecure = false, want true")
	}
	if cfg.OTLPServiceName != "custom-panel" {
		t.Fatalf("OTLPServiceName = %q", cfg.OTLPServiceName)
	}
}

func TestLoadDbClusterHealthConfig(t *testing.T) {
	t.Setenv("PHPANEL_DB_CLUSTER_HEALTH_INTERVAL", "")
	t.Setenv("PHPANEL_DB_CLUSTER_HEALTH_POLL_TIMEOUT", "")

	cfg := Load()
	if cfg.DbClusterHealthInterval != 30*time.Second {
		t.Fatalf("DbClusterHealthInterval default = %s, want 30s", cfg.DbClusterHealthInterval)
	}
	if cfg.DbClusterHealthPollTimeout != 3*time.Second {
		t.Fatalf("DbClusterHealthPollTimeout default = %s, want 3s", cfg.DbClusterHealthPollTimeout)
	}

	t.Setenv("PHPANEL_DB_CLUSTER_HEALTH_INTERVAL", "30s")
	t.Setenv("PHPANEL_DB_CLUSTER_HEALTH_POLL_TIMEOUT", "750ms")

	cfg = Load()
	if cfg.DbClusterHealthInterval != 30*time.Second {
		t.Fatalf("DbClusterHealthInterval = %s, want 30s", cfg.DbClusterHealthInterval)
	}
	if cfg.DbClusterHealthPollTimeout != 750*time.Millisecond {
		t.Fatalf("DbClusterHealthPollTimeout = %s, want 750ms", cfg.DbClusterHealthPollTimeout)
	}
}

func TestLoadDbClusterHealthPollTimeoutFallsBackToThreeSeconds(t *testing.T) {
	tests := []string{"not-a-duration", "0", "-1s"}
	for _, input := range tests {
		t.Run(input, func(t *testing.T) {
			t.Setenv("PHPANEL_DB_CLUSTER_HEALTH_POLL_TIMEOUT", input)

			cfg := Load()
			if cfg.DbClusterHealthPollTimeout != 3*time.Second {
				t.Fatalf("DbClusterHealthPollTimeout = %s, want 3s", cfg.DbClusterHealthPollTimeout)
			}
		})
	}
}

func TestLoadRetentionPruneInterval(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "default", want: 24 * time.Hour},
		{name: "custom", value: "6h", want: 6 * time.Hour},
		{name: "disabled", value: "0s", want: 0},
		{name: "invalid", value: "not-a-duration", want: 24 * time.Hour},
		{name: "negative", value: "-1h", want: 24 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PHPANEL_RETENTION_PRUNE_INTERVAL", tt.value)

			cfg := Load()
			if cfg.RetentionPruneInterval != tt.want {
				t.Fatalf("RetentionPruneInterval = %s, want %s", cfg.RetentionPruneInterval, tt.want)
			}
		})
	}
}

func TestLoadCSMAutoResponse(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true, "1": true, "nope": false} {
		t.Setenv("PHPANEL_CSM_AUTO_RESPONSE", value)
		if got := Load().CSMAutoResponse; got != want {
			t.Errorf("PHPANEL_CSM_AUTO_RESPONSE=%q: CSMAutoResponse = %v, want %v", value, got, want)
		}
	}
}

func TestLoadCSMRetention(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "default", want: 90 * 24 * time.Hour},
		{name: "custom", value: "30", want: 30 * 24 * time.Hour},
		{name: "disabled", value: "0", want: 0},
		{name: "invalid", value: "30d", want: 90 * 24 * time.Hour},
		{name: "negative", value: "-1", want: 90 * 24 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PHPANEL_CSM_RETENTION_DAYS", tt.value)
			if got := Load().CSMRetention; got != tt.want {
				t.Fatalf("CSMRetention = %s, want %s", got, tt.want)
			}
		})
	}
}

// A fresh install must alert, scan for drift and track database cluster
// health without extra configuration. "0s" still turns each job off.
func TestLoadBackgroundJobIntervals(t *testing.T) {
	jobs := []struct {
		env  string
		get  func(*Config) time.Duration
		want time.Duration
	}{
		{env: "PHPANEL_ALERT_EVAL_INTERVAL", get: func(c *Config) time.Duration { return c.AlertEvalInterval }, want: 5 * time.Minute},
		{env: "PHPANEL_ORPHAN_SCAN_INTERVAL", get: func(c *Config) time.Duration { return c.OrphanScanInterval }, want: time.Hour},
		{env: "PHPANEL_DB_CLUSTER_HEALTH_INTERVAL", get: func(c *Config) time.Duration { return c.DbClusterHealthInterval }, want: 30 * time.Second},
	}
	for _, job := range jobs {
		for _, tt := range []struct {
			name  string
			value string
			want  time.Duration
		}{
			{name: "default", want: job.want},
			{name: "custom", value: "7m", want: 7 * time.Minute},
			{name: "disabled", value: "0s", want: 0},
			{name: "disabled bare zero", value: "0", want: 0},
			{name: "invalid", value: "not-a-duration", want: job.want},
			{name: "negative", value: "-1m", want: job.want},
		} {
			t.Run(job.env+"/"+tt.name, func(t *testing.T) {
				t.Setenv(job.env, tt.value)
				if got := job.get(Load()); got != tt.want {
					t.Fatalf("%s=%q: got %s, want %s", job.env, tt.value, got, tt.want)
				}
			})
		}
	}
}

func TestParseNonNegativeInt(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		fallback int
		want     int
	}{
		{name: "valid", input: "42", fallback: 7, want: 42},
		{name: "trimmed", input: " 5 ", fallback: 7, want: 5},
		{name: "zero", input: "0", fallback: 7, want: 0},
		{name: "negative fallback", input: "-1", fallback: 7, want: 7},
		{name: "bad fallback", input: "not-a-number", fallback: 7, want: 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseNonNegativeInt(tt.input, tt.fallback); got != tt.want {
				t.Fatalf("parseNonNegativeInt(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestLoadJWTSecretPrevious(t *testing.T) {
	t.Setenv("JWT_SECRET", "primary-secret")
	t.Setenv("JWT_SECRET_PREVIOUS", "previous-secret")

	cfg := Load()

	if cfg.JWTSecret != "primary-secret" {
		t.Fatalf("JWTSecret = %q, want primary-secret", cfg.JWTSecret)
	}
	if cfg.JWTSecretPrevious != "previous-secret" {
		t.Fatalf("JWTSecretPrevious = %q, want previous-secret", cfg.JWTSecretPrevious)
	}
	if got, want := cfg.JWTSecrets(), []string{"primary-secret", "previous-secret"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("JWTSecrets() = %#v, want %#v", got, want)
	}
}

func TestValidateRejectsDuplicateJWTSecrets(t *testing.T) {
	cfg := &Config{JWTSecret: "same", JWTSecretPrevious: "same"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject identical JWT_SECRET and JWT_SECRET_PREVIOUS")
	}
}

func TestValidateRejectsDevSecretByDefault(t *testing.T) {
	cfg := &Config{JWTSecret: devJWTSecret}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject the built-in dev JWT secret unless dev mode is enabled")
	}
}

func TestValidateAllowsDevSecretInDevMode(t *testing.T) {
	cfg := &Config{JWTSecret: devJWTSecret, DevMode: true}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate must accept the dev JWT secret when dev mode is on: %v", err)
	}
}

func TestValidateRejectsPlaceholderJWTSecret(t *testing.T) {
	cfg := &Config{JWTSecret: "change-me-in-production", DevMode: true}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject deployment placeholder JWT secrets even in dev mode")
	}
}

func TestValidateRejectsUnsafePreviousJWTSecret(t *testing.T) {
	cfg := &Config{
		JWTSecret:         "primary-secret",
		JWTSecretPrevious: devJWTSecret,
		DevMode:           true,
	}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject known unsafe JWT_SECRET_PREVIOUS values")
	}
}

func TestLoadDevMode(t *testing.T) {
	t.Setenv("PHPANEL_DEV_MODE", "1")

	if cfg := Load(); !cfg.DevMode {
		t.Fatal("Load must set DevMode from PHPANEL_DEV_MODE")
	}
}

const (
	testHexKeyA = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testHexKeyB = "0f0e0d0c0b0a09080706050403020100ffffffffffffffffffffffffffffffff"
)

func TestLoadEncryptionKeyPrevious(t *testing.T) {
	t.Setenv("ENCRYPTION_KEY", testHexKeyA)
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", testHexKeyB)

	cfg := Load()

	if cfg.EncryptionKey != testHexKeyA {
		t.Fatalf("EncryptionKey = %q", cfg.EncryptionKey)
	}
	if cfg.EncryptionKeyPrevious != testHexKeyB {
		t.Fatalf("EncryptionKeyPrevious = %q", cfg.EncryptionKeyPrevious)
	}
	if got, want := cfg.EncryptionKeys(), []string{testHexKeyA, testHexKeyB}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EncryptionKeys() = %#v, want %#v", got, want)
	}
}

func TestEncryptionKeyringDecryptsPrevious(t *testing.T) {
	cfg := &Config{EncryptionKey: testHexKeyA, EncryptionKeyPrevious: testHexKeyB}

	kr, err := cfg.EncryptionKeyring()
	if err != nil {
		t.Fatal(err)
	}
	// A ciphertext written under the previous key must still decrypt.
	legacy, err := crypto.Encrypt([]byte("legacy"), testHexKeyB)
	if err != nil {
		t.Fatal(err)
	}
	got, err := kr.Decrypt(legacy)
	if err != nil {
		t.Fatalf("keyring should decrypt previous-key data: %v", err)
	}
	if string(got) != "legacy" {
		t.Fatalf("got %q, want legacy", got)
	}
}

func TestValidateRejectsDuplicateEncryptionKeys(t *testing.T) {
	cfg := &Config{JWTSecret: "x", EncryptionKey: testHexKeyA, EncryptionKeyPrevious: testHexKeyA}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject identical ENCRYPTION_KEY and ENCRYPTION_KEY_PREVIOUS")
	}
}

func TestValidateRejectsDuplicateEncryptionKeysWithDifferentHexCase(t *testing.T) {
	cfg := &Config{JWTSecret: "x", EncryptionKey: strings.ToUpper(testHexKeyA), EncryptionKeyPrevious: testHexKeyA}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject equal ENCRYPTION_KEY and ENCRYPTION_KEY_PREVIOUS regardless of hex case")
	}
}

func TestValidateRejectsInvalidEncryptionKeyPrimary(t *testing.T) {
	cfg := &Config{JWTSecret: "x", EncryptionKey: "nothex"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject a non-hex ENCRYPTION_KEY")
	}
}

func TestValidateRejectsInvalidEncryptionKeyPrevious(t *testing.T) {
	cfg := &Config{JWTSecret: "x", EncryptionKey: testHexKeyA, EncryptionKeyPrevious: "nothex"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject a non-hex ENCRYPTION_KEY_PREVIOUS")
	}
}

func TestValidateRejectsPreviousWithoutPrimary(t *testing.T) {
	cfg := &Config{JWTSecret: "x", EncryptionKey: "", EncryptionKeyPrevious: testHexKeyB}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject ENCRYPTION_KEY_PREVIOUS set without ENCRYPTION_KEY")
	}
}

func TestPanelHostnames(t *testing.T) {
	cfg := &Config{
		PublicURL:        "https://Panel.Example.Test.",
		AccountPublicURL: "https://my.example.test:8443/",
		AdminPublicURL:   "",
		AppURLs: map[string]string{
			"webmail":      "https://mail.example.test",
			"file-manager": "http://[2001:db8::1]:5174",
			"broken":       "::not a url::",
		},
		GRPCServerAddrs: []string{"grpc.example.test", "203.0.113.10", "rpc.example.test:9443", "GRPC.example.test"},
	}

	got := cfg.PanelHostnames()

	want := []string{
		"2001:db8::1",
		"203.0.113.10",
		"grpc.example.test",
		"mail.example.test",
		"my.example.test",
		"panel.example.test",
		"rpc.example.test",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PanelHostnames() = %v, want %v", got, want)
	}
}

func TestPanelHostnamesAcceptsURLsWithoutScheme(t *testing.T) {
	cfg := &Config{PublicURL: "panel.example.test:7979", AdminPublicURL: "admin.example.test"}

	got := cfg.PanelHostnames()

	want := []string{"admin.example.test", "panel.example.test"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PanelHostnames() = %v, want %v", got, want)
	}
}

func TestPanelHostnamesCanonicalizesOrigins(t *testing.T) {
	for _, tt := range []struct {
		raw  string
		want string
	}{
		{"https://BÜCHER.example.:8443/", "xn--bcher-kva.example"},
		{"https://panel。example。/", "panel.example"},
		{"123panel.example:7979", "123panel.example"},
		{"127.0.0.1:7979", "127.0.0.1"},
		{"[2001:db8::1]:7979", "2001:db8::1"},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			for _, cfg := range []*Config{
				{PublicURL: tt.raw},
				{AccountPublicURL: tt.raw},
				{AdminPublicURL: tt.raw},
				{AppURLs: map[string]string{"webmail": tt.raw}},
			} {
				if got := cfg.PanelHostnames(); !reflect.DeepEqual(got, []string{tt.want}) {
					t.Errorf("PanelHostnames() = %v, want [%s]", got, tt.want)
				}
			}
		})
	}
}

func TestPanelHostnamesCanonicalizesGRPCNames(t *testing.T) {
	cfg := &Config{GRPCServerAddrs: []string{"BÜCHER.example.:9443", "xn--bcher-kva.example"}}
	if got := cfg.PanelHostnames(); !reflect.DeepEqual(got, []string{"xn--bcher-kva.example"}) {
		t.Fatalf("PanelHostnames() = %v, want [xn--bcher-kva.example]", got)
	}
}
