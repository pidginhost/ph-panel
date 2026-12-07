package main

import (
	"log"
	"os"

	"github.com/pidginhost/ph-panel/apps/APPNAME/internal/api"
	"github.com/pidginhost/ph-panel/apps/APPNAME/internal/config"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func main() {
	cfg := config.Load()

	router := api.NewRouter(existingStaticDir(cfg.StaticDir))

	addr := ":" + cfg.Port
	log.Printf("Starting %s server on %s", "APPNAME", addr)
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
