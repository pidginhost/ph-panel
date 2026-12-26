package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// PanelConfig holds connection details for a PH Panel instance.
type PanelConfig struct {
	PanelURL string
	APIToken string
}

// ErrPanelUnauthorized reports that the panel rejected the session's access
// token. Core mints that token at launch with a short lifetime, so this is
// the normal end of a web session, not a server fault.
var ErrPanelUnauthorized = errors.New("panel rejected the session token")

// ErrNoImportableRecords identifies a panel refusal before any records changed.
var ErrNoImportableRecords = errors.New("no_importable_records")

// ErrImportChanged means the number of records to delete changed after preview.
var ErrImportChanged = errors.New("dns_import_changed")

// panelError is a request the panel refused.
type panelError struct {
	status  int
	message string
}

func (e *panelError) Error() string { return e.message }

// PanelAdapter implements DNSAdapter by calling the PH Panel core DNS API.
type PanelAdapter struct {
	client   *http.Client
	baseURL  string
	apiToken string
}

// NewPanelAdapter creates a new adapter that connects to a PH Panel instance.
func NewPanelAdapter(cfg PanelConfig) (*PanelAdapter, error) {
	if cfg.PanelURL == "" {
		return nil, fmt.Errorf("panel URL is required")
	}
	if cfg.APIToken == "" {
		return nil, fmt.Errorf("API token is required")
	}
	baseURL := strings.TrimRight(cfg.PanelURL, "/")
	return &PanelAdapter{
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
		baseURL:  baseURL,
		apiToken: cfg.APIToken,
	}, nil
}

func (a *PanelAdapter) ProviderName() string { return "panel" }
func (a *PanelAdapter) Close() error         { return nil }

func (a *PanelAdapter) Ping(ctx context.Context) error {
	var result map[string]string
	return a.doRequest(ctx, "GET", "/api/health", nil, &result)
}

func (a *PanelAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	var zones []Zone
	if err := a.doRequest(ctx, "GET", "/api/account/dns/zones", nil, &zones); err != nil {
		return nil, err
	}
	if zones == nil {
		zones = []Zone{}
	}
	return zones, nil
}

func (a *PanelAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	var zone Zone
	if err := a.doRequest(ctx, "GET", "/api/account/domains/"+zoneID+"/dns", nil, &zone); err != nil {
		return nil, err
	}
	return &zone, nil
}

func (a *PanelAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	var records []Record
	if err := a.doRequest(ctx, "GET", "/api/account/domains/"+zoneID+"/dns/records", nil, &records); err != nil {
		return nil, err
	}
	if records == nil {
		records = []Record{}
	}
	return records, nil
}

func (a *PanelAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	var record Record
	if err := a.doRequest(ctx, "POST", "/api/account/domains/"+zoneID+"/dns/records", input, &record); err != nil {
		return nil, err
	}
	return &record, nil
}

func (a *PanelAdapter) UpdateRecord(ctx context.Context, zoneID string, recordID string, input RecordInput) (*Record, error) {
	var record Record
	path := "/api/account/domains/" + zoneID + "/dns/records/" + recordID
	if err := a.doRequest(ctx, "PUT", path, input, &record); err != nil {
		return nil, err
	}
	return &record, nil
}

func (a *PanelAdapter) DeleteRecord(ctx context.Context, zoneID string, recordID string) error {
	path := "/api/account/domains/" + zoneID + "/dns/records/" + recordID
	return a.doRequestRaw(ctx, "DELETE", path, nil)
}

func (a *PanelAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	var result struct {
		BindData string `json:"bind_data"`
	}
	if err := a.doRequest(ctx, "GET", "/api/account/domains/"+zoneID+"/dns/export", nil, &result); err != nil {
		return "", err
	}
	return result.BindData, nil
}

// PreviewImport uses its own path, so a panel from before previews answers 404
// and never takes the request for an import.
func (a *PanelAdapter) PreviewImport(ctx context.Context, zoneID string, bindData string) (*ImportPreview, error) {
	preview := ImportPreview{Replaces: true, Counted: true}
	err := a.doRequest(ctx, "POST", "/api/account/domains/"+zoneID+"/dns/import/preview",
		map[string]string{"bind_data": bindData}, &preview)
	if refused, ok := errors.AsType[*panelError](err); ok && refused.status == http.StatusNotFound {
		return &ImportPreview{Replaces: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &preview, nil
}

func (a *PanelAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	return a.importZone(ctx, zoneID, bindData, nil)
}

// ImportZone checks the preview count for panel imports. Additive providers
// have no replacement count.
func ImportZone(ctx context.Context, a DNSAdapter, zoneID, bindData string, expected *int) ([]Record, error) {
	if panel, ok := a.(*PanelAdapter); ok {
		return panel.importZone(ctx, zoneID, bindData, expected)
	}
	return a.ImportZone(ctx, zoneID, bindData)
}

func (a *PanelAdapter) importZone(ctx context.Context, zoneID, bindData string, expected *int) ([]Record, error) {
	body := map[string]any{"bind_data": bindData}
	if expected != nil {
		body["expected_replace"] = *expected
	}
	var result struct {
		Imported int      `json:"imported"`
		Records  []Record `json:"records"`
	}
	if err := a.doRequest(ctx, "POST", "/api/account/domains/"+zoneID+"/dns/import", body, &result); err != nil {
		return nil, err
	}
	return result.Records, nil
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

// jsonEnvelope is the response shape from PH Panel core (httputil.RespondJSON).
type jsonEnvelope struct {
	Data  json.RawMessage `json:"data"`
	Error string          `json:"error"`
}

// doRequest sends an authenticated JSON request and decodes the response data envelope.
func (a *PanelAdapter) doRequest(ctx context.Context, method, path string, body any, result any) error {
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.apiToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("panel %s %s: %w", method, path, ErrPanelUnauthorized)
	}
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		var envelope jsonEnvelope
		if json.Unmarshal(respBody, &envelope) == nil && envelope.Error != "" {
			if resp.StatusCode == http.StatusConflict && envelope.Error == ErrImportChanged.Error() {
				return ErrImportChanged
			}
			if resp.StatusCode == http.StatusUnprocessableEntity && envelope.Error == ErrNoImportableRecords.Error() {
				return ErrNoImportableRecords
			}
			return &panelError{resp.StatusCode, "panel error: " + envelope.Error}
		}
		return &panelError{resp.StatusCode, fmt.Sprintf("panel returned status %d", resp.StatusCode)}
	}

	if result == nil {
		return nil
	}

	// Unwrap the data envelope
	var envelope jsonEnvelope
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return fmt.Errorf("decode envelope: %w", err)
	}
	if envelope.Error != "" {
		return fmt.Errorf("panel error: %s", envelope.Error)
	}
	if len(envelope.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(envelope.Data, result); err != nil {
		return fmt.Errorf("decode data: %w", err)
	}
	return nil
}

// doRequestRaw sends an authenticated request and only checks for errors (no body decode).
func (a *PanelAdapter) doRequestRaw(ctx context.Context, method, path string, body any) error {
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.apiToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("panel %s %s: %w", method, path, ErrPanelUnauthorized)
	}
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(resp.Body)
		var envelope jsonEnvelope
		if json.Unmarshal(respBody, &envelope) == nil && envelope.Error != "" {
			return fmt.Errorf("panel error: %s", envelope.Error)
		}
		return fmt.Errorf("panel returned status %d", resp.StatusCode)
	}
	return nil
}
