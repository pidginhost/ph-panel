package adapter

import (
	"context"
	"fmt"

	"github.com/vultr/govultr/v3"
	"golang.org/x/oauth2"
)

// VultrConfig holds connection parameters for Vultr DNS.
type VultrConfig struct {
	APIKey string
}

// VultrAdapter implements DNSAdapter for Vultr DNS.
type VultrAdapter struct {
	client *govultr.Client
}

func NewVultrAdapter(cfg VultrConfig) (*VultrAdapter, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("vultr: api_key is required")
	}

	tokenSrc := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cfg.APIKey})
	httpClient := oauth2.NewClient(context.Background(), tokenSrc)
	client := govultr.NewClient(httpClient)

	return &VultrAdapter{client: client}, nil
}

func (a *VultrAdapter) ProviderName() string { return "vultr" }
func (a *VultrAdapter) Close() error         { return nil }

func (a *VultrAdapter) Ping(ctx context.Context) error {
	_, _, resp, err := a.client.Domain.List(ctx, &govultr.ListOptions{PerPage: 1})
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	return err
}

func (a *VultrAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	var zones []Zone
	opt := &govultr.ListOptions{PerPage: 100}

	for {
		domains, meta, resp, err := a.client.Domain.List(ctx, opt)
		if resp != nil {
			resp.Body.Close() //nolint:errcheck
		}
		if err != nil {
			return nil, fmt.Errorf("vultr: list zones: %w", err)
		}

		for _, d := range domains {
			zones = append(zones, Zone{
				ID:     d.Domain,
				Name:   d.Domain,
				Status: "active",
			})
		}

		if meta.Links.Next == "" {
			break
		}
		opt.Cursor = meta.Links.Next
	}

	return zones, nil
}

func (a *VultrAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	d, resp, err := a.client.Domain.Get(ctx, zoneID)
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	if err != nil {
		return nil, fmt.Errorf("vultr: get zone %s: %w", zoneID, err)
	}

	return &Zone{
		ID:     d.Domain,
		Name:   d.Domain,
		Status: "active",
	}, nil
}

func (a *VultrAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	var records []Record
	opt := &govultr.ListOptions{PerPage: 500}

	for {
		vRecs, meta, resp, err := a.client.DomainRecord.List(ctx, zoneID, opt)
		if resp != nil {
			resp.Body.Close() //nolint:errcheck
		}
		if err != nil {
			return nil, fmt.Errorf("vultr: list records for zone %s: %w", zoneID, err)
		}

		for _, r := range vRecs {
			records = append(records, Record{
				ID:       r.ID,
				Type:     r.Type,
				Name:     r.Name,
				Content:  r.Data,
				TTL:      r.TTL,
				Priority: r.Priority,
			})
		}

		if meta.Links.Next == "" {
			break
		}
		opt.Cursor = meta.Links.Next
	}

	return records, nil
}

func (a *VultrAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	req := &govultr.DomainRecordCreateReq{
		Type:     input.Type,
		Name:     input.Name,
		Data:     input.Content,
		TTL:      input.TTL,
		Priority: &input.Priority,
	}

	r, resp, err := a.client.DomainRecord.Create(ctx, zoneID, req)
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	if err != nil {
		return nil, fmt.Errorf("vultr: create record: %w", err)
	}

	return &Record{
		ID:       r.ID,
		Type:     r.Type,
		Name:     r.Name,
		Content:  r.Data,
		TTL:      r.TTL,
		Priority: r.Priority,
	}, nil
}

func (a *VultrAdapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	name := input.Name
	req := &govultr.DomainRecordUpdateReq{
		Name:     &name,
		Type:     input.Type,
		Data:     input.Content,
		TTL:      input.TTL,
		Priority: &input.Priority,
	}

	if err := a.client.DomainRecord.Update(ctx, zoneID, recordID, req); err != nil {
		return nil, fmt.Errorf("vultr: update record %s: %w", recordID, err)
	}

	return &Record{
		ID:       recordID,
		Type:     input.Type,
		Name:     input.Name,
		Content:  input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *VultrAdapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	if err := a.client.DomainRecord.Delete(ctx, zoneID, recordID); err != nil {
		return fmt.Errorf("vultr: delete record %s: %w", recordID, err)
	}
	return nil
}

func (a *VultrAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	records, err := a.ListRecords(ctx, zoneID)
	if err != nil {
		return "", err
	}
	return ExportRecordsToBIND(zoneID, records), nil
}

func (a *VultrAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	inputs, err := ParseBINDRecords(bindData)
	if err != nil {
		return nil, fmt.Errorf("vultr: parse bind data: %w", err)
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
