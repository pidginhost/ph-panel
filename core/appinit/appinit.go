// Package appinit exposes core server creation for embedding in combined servers.
package appinit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"

	core "github.com/pidginhost/ph-panel/core"
	"github.com/pidginhost/ph-panel/core/internal/api"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var Version = api.Version

// Config re-exports core config.
type Config = config.Config

// LoadConfig loads core configuration from environment variables.
func LoadConfig() *Config {
	return config.Load()
}

// Deps holds the shared dependencies.
type Deps struct {
	DB     *sql.DB
	Redis  *redis_store.Store
	Config *Config
}

// ConnectDB establishes the PostgreSQL connection, runs migrations and seals
// legacy TOTP secrets before either server entry point accepts requests.
func ConnectDB(cfg *Config) (*sql.DB, error) {
	keyring, err := cfg.EncryptionKeyring()
	if err != nil {
		return nil, fmt.Errorf("build encryption keyring: %w", err)
	}
	database, err := db.Connect(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	migrationsDir, _ := fs.Sub(core.MigrationsFS, "migrations")
	if err := db.RunMigrations(cfg.DatabaseURL, migrationsDir); err != nil {
		database.Close() //nolint:errcheck
		return nil, err
	}
	sealed, err := repo.NewTOTPSecretRepo(database, keyring).SealLegacy(context.Background())
	switch {
	case errors.Is(err, repo.ErrTOTPEncryptionNotConfigured):
		slog.Warn("plaintext TOTP secrets remain in the database; set ENCRYPTION_KEY to seal them")
	case err != nil:
		database.Close() //nolint:errcheck
		return nil, fmt.Errorf("seal plaintext TOTP secrets: %w", err)
	case sealed > 0:
		slog.Info("sealed plaintext TOTP secrets", "users", sealed)
	}
	return database, nil
}

// ConnectRedis establishes the Redis connection.
func ConnectRedis(redisURL string) (*redis_store.Store, error) {
	return redis_store.Connect(redisURL)
}

// NewAccountMux creates the account-facing HTTP handler (API + optional SPA).
func NewAccountMux(deps Deps, staticDir string) *http.ServeMux {
	apiDeps := api.Deps{DB: deps.DB, Redis: deps.Redis, Config: deps.Config}
	mux := api.NewMux(apiDeps, staticDir)

	// Wrap chi.Mux in http.ServeMux so callers can add more routes
	sm := http.NewServeMux()
	sm.Handle("/", mux)
	return sm
}

// NewAdminMux creates the admin-facing HTTP handler (API + optional SPA).
func NewAdminMux(deps Deps, staticDir string) *http.ServeMux {
	apiDeps := api.Deps{DB: deps.DB, Redis: deps.Redis, Config: deps.Config}
	mux := api.NewMux(apiDeps, staticDir)
	sm := http.NewServeMux()
	sm.Handle("/", mux)
	return sm
}

// NewMux creates a chi.Mux directly (for embedding in another chi router).
func NewMux(deps Deps, staticDir string) http.Handler {
	apiDeps := api.Deps{DB: deps.DB, Redis: deps.Redis, Config: deps.Config}
	return api.NewMux(apiDeps, staticDir)
}
