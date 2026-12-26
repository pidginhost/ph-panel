package api

import (
	"fmt"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

var Version = "dev"

// NewRouter creates the full router for web mode with session-based access.
func NewRouter(cfg appsdk.AppConfig) *chi.Mux {
	store := appsdk.NewStore[adapter.DNSAdapter]()
	return appsdk.NewRouter(cfg, store, adapterFromCredentials, mountRoutes)
}

// mountRoutes registers the DNS API on the session-scoped router.
func mountRoutes(r chi.Router) {
	// Zone operations
	r.Get("/zones", HandleListZones)
	r.Get("/zones/{zoneId}", HandleGetZone)

	// Record operations
	r.Get("/zones/{zoneId}/records", HandleListRecords)
	r.Post("/zones/{zoneId}/records", HandleCreateRecord)
	r.Put("/zones/{zoneId}/records/{recordId}", HandleUpdateRecord)
	r.Delete("/zones/{zoneId}/records/{recordId}", HandleDeleteRecord)

	// Import / Export
	r.Get("/zones/{zoneId}/export", HandleExportZone)
	r.Post("/zones/{zoneId}/import", HandleImportZone)
	r.Post("/zones/{zoneId}/import/preview", HandlePreviewImport)
}

// adapterFromCredentials builds a DNSAdapter from JWT credential claims.
// Expected fields: provider, api_key, api_endpoint (provider-specific).
func adapterFromCredentials(creds map[string]any) (adapter.DNSAdapter, error) {
	provider, _ := creds["provider"].(string)
	apiKey, _ := creds["api_key"].(string)
	apiToken, _ := creds["api_token"].(string)
	email, _ := creds["email"].(string)
	apiEndpoint, _ := creds["api_endpoint"].(string)

	switch provider {
	case "cloudflare":
		return adapter.NewCloudflareAdapter(adapter.CloudflareConfig{
			APIKey: apiKey, APIToken: apiToken, Email: email,
		})
	case "powerdns":
		return adapter.NewPowerDNSAdapter(adapter.PowerDNSConfig{
			APIEndpoint: apiEndpoint, APIKey: apiKey,
		})
	case "route53":
		accessKeyID, _ := creds["access_key_id"].(string)
		secretAccessKey, _ := creds["secret_access_key"].(string)
		region, _ := creds["region"].(string)
		return adapter.NewRoute53Adapter(adapter.Route53Config{
			AccessKeyID: accessKeyID, SecretAccessKey: secretAccessKey, Region: region,
		})
	case "digitalocean":
		return adapter.NewDigitalOceanAdapter(adapter.DigitalOceanConfig{
			APIToken: apiToken,
		})
	case "hetzner":
		return adapter.NewHetznerAdapter(adapter.HetznerConfig{
			APIToken: apiToken,
		})
	case "panel":
		panelURL, _ := creds["panel_url"].(string)
		panelToken, _ := creds["api_token"].(string)
		return adapter.NewPanelAdapter(adapter.PanelConfig{
			PanelURL: panelURL, APIToken: panelToken,
		})
	default:
		return nil, fmt.Errorf("unsupported DNS provider: %q", provider)
	}
}
