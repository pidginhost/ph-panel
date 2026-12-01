package config

import "os"

type Config struct {
	Port       string
	CoreAPIURL string
	DataDir    string
	StaticDir  string
}

func Load() *Config {
	return &Config{
		Port:       getEnv("PORT", "8081"),
		CoreAPIURL: getEnv("CORE_API_URL", "http://localhost:8080"),
		DataDir:    getEnv("DATA_DIR", ""),
		StaticDir:  getEnv("STATIC_DIR", "frontend/dist"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
