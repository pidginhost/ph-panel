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

// PowerDNSConfig holds connection parameters for a PowerDNS Authoritative server.
type PowerDNSConfig struct {
	APIEndpoint string // e.g. "http://ns1.example.com:8081"
	APIKey      string // X-API-Key header value
}

// PowerDNSAdapter implements DNSAdapter for PowerDNS Authoritative HTTP API.
type PowerDNSAdapter struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

func NewPowerDNSAdapter(cfg PowerDNSConfig) (*PowerDNSAdapter, error) {
	if cfg.APIEndpoint == "" {
		return nil, fmt.Errorf("powerdns: api_endpoint is required")
	}
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("powerdns: api_key is required")
	}
	endpoint := strings.TrimRight(cfg.APIEndpoint, "/")
	return &PowerDNSAdapter{
		endpoint: endpoint,
		apiKey:   cfg.APIKey,
		client:   &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (a *PowerDNSAdapter) ProviderName() string { return "powerdns" }
func (a *PowerDNSAdapter) Close() error         { return nil }

func (a *PowerDNSAdapter) Ping(ctx context.Context) error {
	_, err := a.doRequest(ctx, "GET", "/api/v1/servers/localhost", nil)
	return err
}

// PowerDNS API types
type pdnsZone struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Kind        string      `json:"kind"`
	Serial      int         `json:"serial"`
	Nameservers []string    `json:"nameservers"`
	RRSets      []pdnsRRSet `json:"rrsets,omitempty"`
}

type pdnsRRSet struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	TTL      int           `json:"ttl"`
	Records  []pdnsRecord  `json:"records"`
	Comments []pdnsComment `json:"comments,omitempty"`
}

type pdnsRecord struct {
	Content  string `json:"content"`
	Disabled bool   `json:"disabled"`
}

type pdnsComment struct {
	Content string `json:"content"`
}

func (a *PowerDNSAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	body, err := a.doRequest(ctx, "GET", "/api/v1/servers/localhost/zones", nil)
	if err != nil {
		return nil, fmt.Errorf("powerdns: list zones: %w", err)
	}

	var pdnsZones []pdnsZone
	if err := json.Unmarshal(body, &pdnsZones); err != nil {
		return nil, fmt.Errorf("powerdns: decode zones: %w", err)
	}

	zones := make([]Zone, 0, len(pdnsZones))
	for _, z := range pdnsZones {
		zones = append(zones, Zone{
			ID:          z.ID,
			Name:        strings.TrimSuffix(z.Name, "."),
			Status:      z.Kind,
			Nameservers: z.Nameservers,
		})
	}
	return zones, nil
}

func (a *PowerDNSAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	body, err := a.doRequest(ctx, "GET", "/api/v1/servers/localhost/zones/"+zoneID, nil)
	if err != nil {
		return nil, fmt.Errorf("powerdns: get zone %s: %w", zoneID, err)
	}

	var z pdnsZone
	if err := json.Unmarshal(body, &z); err != nil {
		return nil, fmt.Errorf("powerdns: decode zone: %w", err)
	}

	recordCount := 0
	for _, rr := range z.RRSets {
		recordCount += len(rr.Records)
	}

	return &Zone{
		ID:          z.ID,
		Name:        strings.TrimSuffix(z.Name, "."),
		Status:      z.Kind,
		Nameservers: z.Nameservers,
		RecordCount: recordCount,
	}, nil
}

func (a *PowerDNSAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	body, err := a.doRequest(ctx, "GET", "/api/v1/servers/localhost/zones/"+zoneID, nil)
	if err != nil {
		return nil, fmt.Errorf("powerdns: list records for zone %s: %w", zoneID, err)
	}

	var z pdnsZone
	if err := json.Unmarshal(body, &z); err != nil {
		return nil, fmt.Errorf("powerdns: decode zone: %w", err)
	}

	var records []Record
	for _, rr := range z.RRSets {
		comment := ""
		if len(rr.Comments) > 0 {
			comment = rr.Comments[0].Content
		}
		for i, rec := range rr.Records {
			priority, content := parsePriorityFromContent(rr.Type, rec.Content)
			records = append(records, Record{
				ID:       fmt.Sprintf("%s|%s|%d", rr.Name, rr.Type, i),
				Type:     rr.Type,
				Name:     strings.TrimSuffix(rr.Name, "."),
				Content:  strings.TrimSuffix(content, "."),
				TTL:      rr.TTL,
				Priority: priority,
				Comment:  comment,
			})
		}
	}
	return records, nil
}

func (a *PowerDNSAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	content := buildPDNSContent(input)
	patch := map[string]interface{}{
		"rrsets": []map[string]interface{}{
			{
				"name":       ensureTrailingDot(input.Name, zoneID),
				"type":       input.Type,
				"ttl":        input.TTL,
				"changetype": "REPLACE",
				"records": []map[string]interface{}{
					{"content": content, "disabled": false},
				},
			},
		},
	}

	payload, _ := json.Marshal(patch)
	_, err := a.doRequest(ctx, "PATCH", "/api/v1/servers/localhost/zones/"+zoneID, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("powerdns: create record: %w", err)
	}

	name := ensureTrailingDot(input.Name, zoneID)
	return &Record{
		ID:       fmt.Sprintf("%s|%s|0", name, input.Type),
		Type:     input.Type,
		Name:     strings.TrimSuffix(name, "."),
		Content:  input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *PowerDNSAdapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	// PowerDNS uses RRSet replacement — same as create
	return a.CreateRecord(ctx, zoneID, input)
}

func (a *PowerDNSAdapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	parts := strings.SplitN(recordID, "|", 3)
	if len(parts) < 2 {
		return fmt.Errorf("powerdns: invalid record ID: %s", recordID)
	}
	name, recType := parts[0], parts[1]

	patch := map[string]interface{}{
		"rrsets": []map[string]interface{}{
			{
				"name":       name,
				"type":       recType,
				"changetype": "DELETE",
			},
		},
	}

	payload, _ := json.Marshal(patch)
	_, err := a.doRequest(ctx, "PATCH", "/api/v1/servers/localhost/zones/"+zoneID, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("powerdns: delete record: %w", err)
	}
	return nil
}

func (a *PowerDNSAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	body, err := a.doRequest(ctx, "GET", "/api/v1/servers/localhost/zones/"+zoneID+"/export", nil)
	if err != nil {
		return "", fmt.Errorf("powerdns: export zone %s: %w", zoneID, err)
	}
	return string(body), nil
}

func (a *PowerDNSAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	inputs, err := ParseBINDRecords(bindData)
	if err != nil {
		return nil, fmt.Errorf("powerdns: parse bind data: %w", err)
	}

	var created []Record
	for _, inp := range inputs {
		rec, err := a.CreateRecord(ctx, zoneID, inp)
		if err != nil {
			continue
		}
		created = append(created, *rec)
	}
	return created, nil
}

func (a *PowerDNSAdapter) doRequest(ctx context.Context, method, path string, body io.Reader) ([]byte, error) {
	url := a.endpoint + path
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", a.apiKey)
	req.Header.Set("Content-Type", "application/json")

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
		return nil, fmt.Errorf("powerdns API error %d: %s", resp.StatusCode, string(data))
	}
	return data, nil
}

// ensureTrailingDot makes sure a name is FQDN (ends with .) for PowerDNS.
func ensureTrailingDot(name, zoneID string) string {
	if name == "@" || name == "" {
		return zoneID
	}
	if !strings.HasSuffix(name, ".") {
		if !strings.Contains(name, ".") {
			// Relative name — append zone
			zoneName := strings.TrimSuffix(zoneID, ".")
			return name + "." + zoneName + "."
		}
		return name + "."
	}
	return name
}

// buildPDNSContent formats record content for PowerDNS (e.g. MX needs "priority target").
func buildPDNSContent(input RecordInput) string {
	switch input.Type {
	case "MX":
		return fmt.Sprintf("%d %s.", input.Priority, strings.TrimSuffix(input.Content, "."))
	case "SRV":
		return fmt.Sprintf("%d %s", input.Priority, input.Content)
	default:
		content := input.Content
		if input.Type == "CNAME" || input.Type == "NS" {
			content = strings.TrimSuffix(content, ".") + "."
		}
		return content
	}
}

// parsePriorityFromContent extracts priority from MX/SRV content strings.
func parsePriorityFromContent(recType, content string) (int, string) {
	if recType != "MX" && recType != "SRV" {
		return 0, content
	}
	parts := strings.SplitN(content, " ", 2)
	if len(parts) < 2 {
		return 0, content
	}
	priority := 0
	fmt.Sscanf(parts[0], "%d", &priority) //nolint:errcheck
	return priority, parts[1]
}
