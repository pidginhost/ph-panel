package main

import (
	"log"
	"os"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/api"
	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/config"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}

	appCfg := appsdk.AppConfig{
		Name:      "dns-manager",
		Version:   api.Version,
		StaticDir: existingStaticDir(cfg.StaticDir),
		JWTSecret: cfg.JWTSecret,
		PanelURL:  cfg.PanelURL,
	}

	router := api.NewRouter(appCfg)

	addr := ":" + cfg.Port
	log.Printf("Starting dns-manager server on %s", addr)
	srv := appsdk.NewServer(addr, router)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func existingStaticDir(staticDir string) string {
	if staticDir == "" {
		return ""
	}
	if _, err := os.Stat(staticDir); err != nil {
		return ""
	}
	return staticDir
}
