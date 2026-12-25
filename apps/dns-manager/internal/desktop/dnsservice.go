package desktop

import (
	"context"
	"errors"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/adapter"
)

var errNotConnected = errors.New("no active connection")

// DNSService exposes DNS operations to the Wails frontend.
type DNSService struct {
	ctx        context.Context
	adapter    adapter.DNSAdapter
	logService *LogService
}

func NewDNSService() *DNSService {
	return &DNSService{}
}

func (s *DNSService) SetLogService(ls *LogService) {
	s.logService = ls
}

// ServiceStartup keeps the application context for adapter calls.
func (s *DNSService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.ctx = ctx
	return nil
}

func (s *DNSService) IsConnected() bool {
	return s.adapter != nil
}

func (s *DNSService) ProviderName() string {
	if s.adapter == nil {
		return ""
	}
	return s.adapter.ProviderName()
}

// ConnectCloudflare creates a Cloudflare adapter.
func (s *DNSService) ConnectCloudflare(apiKey, apiToken, email string) error {
	a, err := adapter.NewCloudflareAdapter(adapter.CloudflareConfig{
		APIKey: apiKey, APIToken: apiToken, Email: email,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectPowerDNS creates a PowerDNS adapter.
func (s *DNSService) ConnectPowerDNS(apiEndpoint, apiKey string) error {
	a, err := adapter.NewPowerDNSAdapter(adapter.PowerDNSConfig{
		APIEndpoint: apiEndpoint, APIKey: apiKey,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectRoute53 creates a Route53 adapter.
func (s *DNSService) ConnectRoute53(accessKeyID, secretAccessKey, region string) error {
	a, err := adapter.NewRoute53Adapter(adapter.Route53Config{
		AccessKeyID: accessKeyID, SecretAccessKey: secretAccessKey, Region: region,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectDigitalOcean creates a DigitalOcean adapter.
func (s *DNSService) ConnectDigitalOcean(apiToken string) error {
	a, err := adapter.NewDigitalOceanAdapter(adapter.DigitalOceanConfig{APIToken: apiToken})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectHetzner creates a Hetzner DNS adapter.
func (s *DNSService) ConnectHetzner(apiToken string) error {
	a, err := adapter.NewHetznerAdapter(adapter.HetznerConfig{APIToken: apiToken})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectVultr creates a Vultr DNS adapter.
func (s *DNSService) ConnectVultr(apiKey string) error {
	a, err := adapter.NewVultrAdapter(adapter.VultrConfig{APIKey: apiKey})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectPanel creates a Panel adapter for managing DNS via a PH Panel instance.
func (s *DNSService) ConnectPanel(panelURL, apiToken string) error {
	a, err := adapter.NewPanelAdapter(adapter.PanelConfig{
		PanelURL: panelURL, APIToken: apiToken,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

func (s *DNSService) Disconnect() {
	if s.adapter != nil {
		s.adapter.Close() //nolint:errcheck
		s.adapter = nil
	}
}

func (s *DNSService) setAdapter(a adapter.DNSAdapter) {
	if s.adapter != nil {
		s.adapter.Close() //nolint:errcheck
	}
	s.adapter = a
}

func (s *DNSService) ensureConnected() error {
	if s.adapter == nil {
		return errNotConnected
	}
	return nil
}

// --- Zone operations ---

func (s *DNSService) ListZones() ([]adapter.Zone, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListZones(s.ctx)
}

func (s *DNSService) GetZone(zoneID string) (*adapter.Zone, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.GetZone(s.ctx, zoneID)
}

// --- Record operations ---

func (s *DNSService) ListRecords(zoneID string) ([]adapter.Record, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListRecords(s.ctx, zoneID)
}

func (s *DNSService) CreateRecord(zoneID string, input adapter.RecordInput) (*adapter.Record, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	if err := adapter.ValidateRecordInput(input); err != nil {
		return nil, err
	}
	return s.adapter.CreateRecord(s.ctx, zoneID, input)
}

func (s *DNSService) UpdateRecord(zoneID, recordID string, input adapter.RecordInput) (*adapter.Record, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	if err := adapter.ValidateRecordInput(input); err != nil {
		return nil, err
	}
	return s.adapter.UpdateRecord(s.ctx, zoneID, recordID, input)
}

func (s *DNSService) DeleteRecord(zoneID, recordID string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DeleteRecord(s.ctx, zoneID, recordID)
}

// --- Import / Export ---

func (s *DNSService) PreviewImport(zoneID, bindData string) (*adapter.ImportPreview, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return adapter.PreviewImport(s.ctx, s.adapter, zoneID, bindData)
}

func (s *DNSService) ImportZone(zoneID, bindData string, expectedReplace *int) ([]adapter.Record, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return adapter.ImportZone(s.ctx, s.adapter, zoneID, bindData, expectedReplace)
}

func (s *DNSService) ExportZone(zoneID string) (string, error) {
	if err := s.ensureConnected(); err != nil {
		return "", err
	}
	return s.adapter.ExportZone(s.ctx, zoneID)
}
