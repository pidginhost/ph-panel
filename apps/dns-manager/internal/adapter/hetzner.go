package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HetznerConfig holds connection parameters for Hetzner DNS.
type HetznerConfig struct {
	APIToken string
}

const hetznerBaseURL = "https://dns.hetzner.com/api/v1"

// HetznerAdapter implements DNSAdapter for Hetzner DNS API.
type HetznerAdapter struct {
	token  string
	client *http.Client
}

func NewHetznerAdapter(cfg HetznerConfig) (*HetznerAdapter, error) {
	if cfg.APIToken == "" {
		return nil, fmt.Errorf("hetzner: api_token is required")
	}
	return &HetznerAdapter{
		token:  cfg.APIToken,
		client: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (a *HetznerAdapter) ProviderName() string { return "hetzner" }
func (a *HetznerAdapter) Close() error         { return nil }

func (a *HetznerAdapter) Ping(ctx context.Context) error {
	_, err := a.doRequest(ctx, "GET", "/zones", nil)
	return err
}

// Hetzner API response types
type hetznerZonesResponse struct {
	Zones []hetznerZone `json:"zones"`
}

type hetznerZoneResponse struct {
	Zone hetznerZone `json:"zone"`
}

type hetznerZone struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Status       string   `json:"status"`
	NS           []string `json:"ns"`
	RecordsCount int      `json:"records_count"`
}

type hetznerRecordsResponse struct {
	Records []hetznerRecord `json:"records"`
}

type hetznerRecordResponse struct {
	Record hetznerRecord `json:"record"`
}

type hetznerRecord struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Value  string `json:"value"`
	TTL    int    `json:"ttl"`
	ZoneID string `json:"zone_id"`
}

func (a *HetznerAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	body, err := a.doRequest(ctx, "GET", "/zones", nil)
	if err != nil {
		return nil, fmt.Errorf("hetzner: list zones: %w", err)
	}

	var resp hetznerZonesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("hetzner: decode zones: %w", err)
	}

	zones := make([]Zone, 0, len(resp.Zones))
	for _, z := range resp.Zones {
		zones = append(zones, Zone{
			ID:          z.ID,
			Name:        z.Name,
			Status:      z.Status,
			Nameservers: z.NS,
			RecordCount: z.RecordsCount,
		})
	}
	return zones, nil
}

func (a *HetznerAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	body, err := a.doRequest(ctx, "GET", "/zones/"+zoneID, nil)
	if err != nil {
		return nil, fmt.Errorf("hetzner: get zone %s: %w", zoneID, err)
	}

	var resp hetznerZoneResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("hetzner: decode zone: %w", err)
	}

	z := resp.Zone
	return &Zone{
		ID:          z.ID,
		Name:        z.Name,
		Status:      z.Status,
		Nameservers: z.NS,
		RecordCount: z.RecordsCount,
	}, nil
}

func (a *HetznerAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	body, err := a.doRequest(ctx, "GET", "/records?zone_id="+zoneID, nil)
	if err != nil {
		return nil, fmt.Errorf("hetzner: list records for zone %s: %w", zoneID, err)
	}

	var resp hetznerRecordsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("hetzner: decode records: %w", err)
	}

	records := make([]Record, 0, len(resp.Records))
	for _, r := range resp.Records {
		priority, content := parsePriorityFromContent(r.Type, r.Value)
		records = append(records, Record{
			ID:       r.ID,
			Type:     r.Type,
			Name:     r.Name,
			Content:  content,
			TTL:      r.TTL,
			Priority: priority,
		})
	}
	return records, nil
}

func (a *HetznerAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	value := hetznerValue(input)
	payload, _ := json.Marshal(map[string]interface{}{
		"zone_id": zoneID,
		"type":    input.Type,
		"name":    input.Name,
		"value":   value,
		"ttl":     input.TTL,
	})

	body, err := a.doRequest(ctx, "POST", "/records", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("hetzner: create record: %w", err)
	}

	var resp hetznerRecordResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("hetzner: decode record: %w", err)
	}

	r := resp.Record
	return &Record{
		ID:       r.ID,
		Type:     r.Type,
		Name:     r.Name,
		Content:  input.Content,
		TTL:      r.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *HetznerAdapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	value := hetznerValue(input)
	payload, _ := json.Marshal(map[string]interface{}{
		"zone_id": zoneID,
		"type":    input.Type,
		"name":    input.Name,
		"value":   value,
		"ttl":     input.TTL,
	})

	body, err := a.doRequest(ctx, "PUT", "/records/"+recordID, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("hetzner: update record %s: %w", recordID, err)
	}

	var resp hetznerRecordResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("hetzner: decode record: %w", err)
	}

	r := resp.Record
	return &Record{
		ID:       r.ID,
		Type:     r.Type,
		Name:     r.Name,
		Content:  input.Content,
		TTL:      r.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *HetznerAdapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	_, err := a.doRequest(ctx, "DELETE", "/records/"+recordID, nil)
	if err != nil {
		return fmt.Errorf("hetzner: delete record %s: %w", recordID, err)
	}
	return nil
}

func (a *HetznerAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	// Hetzner has a native zone file export
	body, err := a.doRequest(ctx, "GET", "/zones/"+zoneID+"/export", nil)
	if err != nil {
		return "", fmt.Errorf("hetzner: export zone %s: %w", zoneID, err)
	}
	return string(body), nil
}

func (a *HetznerAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	// Hetzner has a native zone file import
	_, err := a.doRequestRaw(ctx, "POST", "/zones/"+zoneID+"/import", "text/plain", strings.NewReader(bindData))
	if err != nil {
		return nil, fmt.Errorf("hetzner: import zone %s: %w", zoneID, err)
	}

	// Fetch the records after import
	return a.ListRecords(ctx, zoneID)
}

func (a *HetznerAdapter) doRequest(ctx context.Context, method, path string, body io.Reader) ([]byte, error) {
	return a.doRequestRaw(ctx, method, path, "application/json", body)
}

func (a *HetznerAdapter) doRequestRaw(ctx context.Context, method, path, contentType string, body io.Reader) ([]byte, error) {
	url := hetznerBaseURL + path
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Auth-API-Token", a.token)
	req.Header.Set("Content-Type", contentType)

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("hetzner API error %d: %s", resp.StatusCode, string(data))
	}
	return data, nil
}

func hetznerValue(input RecordInput) string {
	switch input.Type {
	case "MX":
		return fmt.Sprintf("%d %s", input.Priority, input.Content)
	case "SRV":
		return fmt.Sprintf("%d %s", input.Priority, input.Content)
	default:
		return input.Content
	}
}
