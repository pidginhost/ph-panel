// Combined PH Panel server — serves core (admin + account) and all tool apps
// from a single binary. Tool apps are mounted under prefix paths:
//
//	/                   → account panel
//	/file-manager/      → file manager app
//	/dns-manager/       → DNS manager app
//	/db-manager/        → database manager app
//
// Admin panel runs on a separate port.
//
// Build: go build -o phpanel ./deploy/combined
// Or via Docker: docker build -f deploy/Dockerfile .
package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	coreInit "github.com/pidginhost/ph-panel/core/appinit"

	dbManager "github.com/pidginhost/ph-panel/apps/db-manager/appinit"
	dnsManager "github.com/pidginhost/ph-panel/apps/dns-manager/appinit"
	fileManager "github.com/pidginhost/ph-panel/apps/file-manager/appinit"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func main() {
	cfg := coreInit.LoadConfig()
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}

	database, err := coreInit.ConnectDB(cfg)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer database.Close() //nolint:errcheck
	slog.Info("connected to database")

	redis, err := coreInit.ConnectRedis(cfg.RedisURL)
	if err != nil {
		log.Fatalf("redis: %v", err)
	}
	defer redis.Close() //nolint:errcheck
	slog.Info("connected to redis")

	deps := coreInit.Deps{DB: database, Redis: redis, Config: cfg}

	jwtSecret := getEnv("JWT_SECRET", cfg.JWTSecret)
	panelURL := getEnv("PANEL_URL", "")

	// --- Account server (main port) ---
	// Core handles / and /api/*, apps are mounted under /app-name/
	accountRouter := chi.NewRouter()
	accountRouter.Mount("/", coreInit.NewMux(deps, existingDir(cfg.AccountStaticDir)))

	mountApp(accountRouter, "/file-manager", "file-manager", fileManager.NewRouter, jwtSecret, panelURL,
		existingDir(getEnv("FILE_MANAGER_STATIC_DIR", "apps/file-manager/frontend/dist")))
	mountApp(accountRouter, "/dns-manager", "dns-manager", dnsManager.NewRouter, jwtSecret, panelURL,
		existingDir(getEnv("DNS_MANAGER_STATIC_DIR", "apps/dns-manager/frontend/dist")))
	mountApp(accountRouter, "/db-manager", "db-manager", dbManager.NewRouter, jwtSecret, panelURL,
		existingDir(getEnv("DB_MANAGER_STATIC_DIR", "apps/db-manager/frontend/dist")))

	accountAddr := cfg.Host + ":" + cfg.Port
	accountServer := appsdk.NewServer(accountAddr, accountRouter)

	// --- Admin server (separate port) ---
	adminServer := appsdk.NewServer(
		cfg.Host+":"+cfg.AdminPort,
		coreInit.NewMux(deps, existingDir(cfg.AdminStaticDir)),
	)

	go func() {
		slog.Info("starting account server", "addr", accountAddr,
			"apps", []string{"/file-manager/", "/dns-manager/", "/db-manager/"})
		if err := accountServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	go func() {
		slog.Info("starting admin server", "addr", cfg.Host+":"+cfg.AdminPort)
		if err := adminServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	accountServer.Shutdown(ctx) //nolint:errcheck
	adminServer.Shutdown(ctx)   //nolint:errcheck
}

func mountApp(mux chi.Router, prefix, name string,
	newRouter func(appsdk.AppConfig) *chi.Mux,
	jwtSecret, panelURL, staticDir string,
) {
	appCfg := appsdk.AppConfig{
		Name:      name,
		Version:   coreInit.Version,
		StaticDir: staticDir,
		JWTSecret: jwtSecret,
		PanelURL:  panelURL,
		BasePath:  prefix,
	}
	appRouter := newRouter(appCfg)
	mux.Mount(prefix, http.StripPrefix(prefix, appRouter))
}

func existingDir(dir string) string {
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return dir
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
