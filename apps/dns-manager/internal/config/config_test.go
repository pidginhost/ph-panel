package config

import "testing"

func TestValidateRejectsDevSecretByDefault(t *testing.T) {
	cfg := &Config{JWTSecret: "dev-secret-change-in-production"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate must reject the built-in dev JWT secret unless dev mode is enabled")
	}
}

func TestValidateAllowsDevSecretInDevMode(t *testing.T) {
	cfg := &Config{JWTSecret: "dev-secret-change-in-production", DevMode: true}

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

func TestLoadDevMode(t *testing.T) {
	t.Setenv("PHPANEL_DEV_MODE", "1")

	if cfg := Load(); !cfg.DevMode {
		t.Fatal("Load must set DevMode from PHPANEL_DEV_MODE")
	}
}
