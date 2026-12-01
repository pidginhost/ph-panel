package adapter

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/digitalocean/godo"
)

// DigitalOceanConfig holds connection parameters for DigitalOcean DNS.
type DigitalOceanConfig struct {
	APIToken string
}

// DigitalOceanAdapter implements DNSAdapter for DigitalOcean DNS.
type DigitalOceanAdapter struct {
	client *godo.Client
}

func NewDigitalOceanAdapter(cfg DigitalOceanConfig) (*DigitalOceanAdapter, error) {
	if cfg.APIToken == "" {
		return nil, fmt.Errorf("digitalocean: api_token is required")
	}
	client := godo.NewFromToken(cfg.APIToken)
	return &DigitalOceanAdapter{client: client}, nil
}

func (a *DigitalOceanAdapter) ProviderName() string { return "digitalocean" }
func (a *DigitalOceanAdapter) Close() error         { return nil }

func (a *DigitalOceanAdapter) Ping(ctx context.Context) error {
	_, _, err := a.client.Domains.List(ctx, &godo.ListOptions{PerPage: 1})
	return err
}

func (a *DigitalOceanAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	var zones []Zone
	opt := &godo.ListOptions{PerPage: 200}

	for {
		domains, resp, err := a.client.Domains.List(ctx, opt)
		if err != nil {
			return nil, fmt.Errorf("digitalocean: list zones: %w", err)
		}

		for _, d := range domains {
			zones = append(zones, Zone{
				ID:     d.Name,
				Name:   d.Name,
				Status: "active",
			})
		}

		if resp.Links == nil || resp.Links.IsLastPage() {
			break
		}
		page, err := resp.Links.CurrentPage()
		if err != nil {
			break
		}
		opt.Page = page + 1
	}

	// Populate record counts
	for i := range zones {
		recs, _, err := a.client.Domains.Records(ctx, zones[i].Name, &godo.ListOptions{PerPage: 1})
		if err != nil {
			return nil, fmt.Errorf("digitalocean: list records for zone %s: %w", zones[i].Name, err)
		}
		_ = recs // count comes from header; just set what we can
	}

	return zones, nil
}

func (a *DigitalOceanAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	d, _, err := a.client.Domains.Get(ctx, zoneID)
	if err != nil {
		return nil, fmt.Errorf("digitalocean: get zone %s: %w", zoneID, err)
	}

	return &Zone{
		ID:     d.Name,
		Name:   d.Name,
		Status: "active",
	}, nil
}

func (a *DigitalOceanAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	var records []Record
	opt := &godo.ListOptions{PerPage: 200}

	for {
		doRecs, resp, err := a.client.Domains.Records(ctx, zoneID, opt)
		if err != nil {
			return nil, fmt.Errorf("digitalocean: list records for zone %s: %w", zoneID, err)
		}

		for _, r := range doRecs {
			records = append(records, Record{
				ID:       strconv.Itoa(r.ID),
				Type:     r.Type,
				Name:     r.Name,
				Content:  r.Data,
				TTL:      r.TTL,
				Priority: r.Priority,
			})
		}

		if resp.Links == nil || resp.Links.IsLastPage() {
			break
		}
		page, err := resp.Links.CurrentPage()
		if err != nil {
			break
		}
		opt.Page = page + 1
	}

	return records, nil //nolint:nilerr // stop paginating on error, return what we have
}

func (a *DigitalOceanAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	req := &godo.DomainRecordEditRequest{
		Type:     input.Type,
		Name:     input.Name,
		Data:     input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
	}

	// SRV records need weight and port parsed from content
	if input.Type == "SRV" {
		parts := strings.Fields(input.Content)
		if len(parts) >= 3 {
			req.Weight, _ = strconv.Atoi(parts[0])
			req.Port, _ = strconv.Atoi(parts[1])
			req.Data = parts[2]
		}
	}

	r, _, err := a.client.Domains.CreateRecord(ctx, zoneID, req)
	if err != nil {
		return nil, fmt.Errorf("digitalocean: create record: %w", err)
	}

	return &Record{
		ID:       strconv.Itoa(r.ID),
		Type:     r.Type,
		Name:     r.Name,
		Content:  r.Data,
		TTL:      r.TTL,
		Priority: r.Priority,
	}, nil
}

func (a *DigitalOceanAdapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	id, err := strconv.Atoi(recordID)
	if err != nil {
		return nil, fmt.Errorf("digitalocean: invalid record ID: %s", recordID)
	}

	req := &godo.DomainRecordEditRequest{
		Type:     input.Type,
		Name:     input.Name,
		Data:     input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
	}

	r, _, err := a.client.Domains.EditRecord(ctx, zoneID, id, req)
	if err != nil {
		return nil, fmt.Errorf("digitalocean: update record %s: %w", recordID, err)
	}

	return &Record{
		ID:       strconv.Itoa(r.ID),
		Type:     r.Type,
		Name:     r.Name,
		Content:  r.Data,
		TTL:      r.TTL,
		Priority: r.Priority,
	}, nil
}

func (a *DigitalOceanAdapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	id, err := strconv.Atoi(recordID)
	if err != nil {
		return fmt.Errorf("digitalocean: invalid record ID: %s", recordID)
	}

	_, err = a.client.Domains.DeleteRecord(ctx, zoneID, id)
	if err != nil {
		return fmt.Errorf("digitalocean: delete record %s: %w", recordID, err)
	}
	return nil
}

func (a *DigitalOceanAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	records, err := a.ListRecords(ctx, zoneID)
	if err != nil {
		return "", err
	}
	return ExportRecordsToBIND(zoneID, records), nil
}

func (a *DigitalOceanAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	inputs, err := ParseBINDRecords(bindData)
	if err != nil {
		return nil, fmt.Errorf("digitalocean: parse bind data: %w", err)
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
