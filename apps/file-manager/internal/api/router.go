package api

import (
	"fmt"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

var Version = "dev"

func NewRouter(cfg appsdk.AppConfig) *chi.Mux {
	store := appsdk.NewStore[adapter.StorageAdapter]()
	return appsdk.NewRouter(cfg, store, adapterFromCredentials, func(r chi.Router) {
		r.Route("/files", func(r chi.Router) {
			r.Get("/capabilities", HandleFileCapabilities)
			r.Get("/list", HandleList)
			r.Get("/directory-usage", HandleDirectoryUsage)
			r.Get("/stat", HandleStat)
			r.Get("/read", HandleRead)
			r.Get("/search", HandleSearch)
			r.Post("/write", HandleWrite)
			r.Post("/mkdir", HandleMkdir)
			r.Post("/delete", HandleDelete)
			r.Post("/move", HandleMove)
			r.Post("/copy", HandleCopy)
			r.Post("/rename", HandleRename)
			r.Post("/chmod", HandleChmod)
			r.Post("/compress", HandleCompress)
			r.Post("/extract", HandleExtract)
		})
	})
}

// adapterFromCredentials builds a StorageAdapter based on the protocol field
// in the JWT credentials map. It never builds a LocalAdapter: the web server
// runs on the panel VM, so a local root would expose the panel's own
// filesystem to the tenant. Local browsing exists only in the desktop app.
func adapterFromCredentials(creds map[string]any) (adapter.StorageAdapter, error) {
	protocol, _ := creds["protocol"].(string)

	switch protocol {
	case "agent":
		// Panel-proxied agent FileService backend. The panel mints a
		// per-session JWT with `panel_url` + `api_token` baked into
		// credentials; the adapter forwards every operation to
		// /api/account/agent-files/... on the panel, which in turn
		// dials the tenant's agent over the existing mTLS channel.
		// No host-specific config — the JWT identifies the tenant.
		panelURL, _ := creds["panel_url"].(string)
		token, _ := creds["api_token"].(string)
		return adapter.NewAgentAdapter(panelURL, token)

	case "ftp":
		host, _ := creds["host"].(string)
		username, _ := creds["username"].(string)
		password, _ := creds["password"].(string)
		rootPath, _ := creds["root_path"].(string)

		port := 21
		if p, ok := creds["port"].(float64); ok {
			port = int(p)
		}

		// Existing web connections predate this flag. Default them to the
		// secure transport; plain FTP must now be selected explicitly.
		tlsEnabled := true
		if t, ok := creds["tls"].(bool); ok {
			tlsEnabled = t
		}

		// Off unless the session explicitly asks for it: the FTP password
		// travels on the control channel.
		insecureTLS := false
		if v, ok := creds["insecure_tls"].(bool); ok {
			insecureTLS = v
		}

		if host == "" {
			return nil, fmt.Errorf("ftp: host is required")
		}

		return adapter.NewFTPAdapter(adapter.FTPConfig{
			Host:                  host,
			Port:                  port,
			Username:              username,
			Password:              password,
			RootPath:              rootPath,
			TLS:                   tlsEnabled,
			InsecureSkipTLSVerify: insecureTLS,
			Timeout:               15 * time.Second,
		})

	default:
		return nil, fmt.Errorf("unsupported protocol: %q", protocol)
	}
}
