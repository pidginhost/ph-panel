// Package appinit exposes the file-manager router for embedding in combined servers.
package appinit

import (
	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/api"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

var Version = api.Version

func NewRouter(cfg appsdk.AppConfig) *chi.Mux {
	return api.NewRouter(cfg)
}
