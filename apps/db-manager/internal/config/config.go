package config

import (
	"os"
	"strings"

	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

type Config struct {
	Port       string
	CoreAPIURL string
	PanelURL   string
	DataDir    string
	StaticDir  string
	DevMode    bool
	JWTSecret  string
}

func Load() *Config {
	return &Config{
		Port:       getEnv("PORT", "8082"),
		CoreAPIURL: getEnv("CORE_API_URL", "http://localhost:8080"),
		PanelURL:   getEnv("PANEL_URL", "http://localhost:5173"),
		DataDir:    getEnv("DATA_DIR", ""),
		StaticDir:  getEnv("STATIC_DIR", "frontend/dist"),
		DevMode:    parseBool(getEnv("PHPANEL_DEV_MODE", "false")),
		JWTSecret:  getEnv("JWT_SECRET", appsdk.DevJWTSecret),
	}
}

func (c *Config) Validate() error {
	return appsdk.ValidateJWTSecret(c.JWTSecret, c.DevMode)
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
