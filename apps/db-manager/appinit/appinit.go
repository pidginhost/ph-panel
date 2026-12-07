// Package appinit exposes the db-manager router for embedding in combined servers.
package appinit

import (
	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/api"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

var Version = api.Version

func NewRouter(cfg appsdk.AppConfig) *chi.Mux {
	return api.NewRouter(cfg)
}
