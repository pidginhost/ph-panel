package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	cfdns "github.com/cloudflare/cloudflare-go/v7/dns"
	"github.com/cloudflare/cloudflare-go/v7/option"
	cfzones "github.com/cloudflare/cloudflare-go/v7/zones"
	"golang.org/x/net/idna"
	"golang.org/x/time/rate"
)

// The SDK root package is not imported: it links every Cloudflare service
// into the binary, about 17 MB. Without its F helper, request fields are set
// through Value and Present. Path parameters read only Value; body fields
// are sent only when Present.

// Page sizes and request rate are the ones cloudflare-go v0 used.
const (
	cloudflareZonesPerPage   = 50
	cloudflareRecordsPerPage = 100
	// Cloudflare allows 1200 requests per 5 minutes per user.
	cloudflareRequestsPerSecond = 4
)

// cloudflareIDNA converts record names the way cloudflare-go v0 did: UTS #46
// lookup mapping to lowercase Punycode, with label checks off.
var cloudflareIDNA = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.ValidateLabels(false))

// CloudflareConfig holds connection parameters for Cloudflare.
type CloudflareConfig struct {
	APIToken string // Scoped API Token (preferred)
	APIKey   string // Global API Key
	Email    string // Required with APIKey
}

// CloudflareAdapter implements DNSAdapter using the Cloudflare API.
type CloudflareAdapter struct {
	zones   *cfzones.ZoneService
	records *cfdns.RecordService
}

// NewCloudflareAdapter creates a Cloudflare adapter.
// Prefers APIToken auth; falls back to APIKey + Email.
func NewCloudflareAdapter(cfg CloudflareConfig) (*CloudflareAdapter, error) {
	return newCloudflareAdapter(cfg, option.WithEnvironmentProduction())
}

// newCloudflareAdapter builds the services from explicit options only. The
// SDK's NewClient would also read CLOUDFLARE_* variables from the process
// environment and send them with every request.
func newCloudflareAdapter(cfg CloudflareConfig, endpoint option.RequestOption) (*CloudflareAdapter, error) {
	var auth []option.RequestOption
	switch {
	case cfg.APIToken != "":
		auth = []option.RequestOption{option.WithAPIToken(cfg.APIToken)}
	case cfg.APIKey != "" && cfg.Email != "":
		auth = []option.RequestOption{option.WithAPIKey(cfg.APIKey), option.WithAPIEmail(cfg.Email)}
	default:
		return nil, fmt.Errorf("cloudflare: either api_token or api_key+email required")
	}

	limiter := rate.NewLimiter(cloudflareRequestsPerSecond, 1)
	throttle := option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		if err := limiter.Wait(req.Context()); err != nil {
			return nil, err
		}
		return next(req)
	})
	opts := append([]option.RequestOption{endpoint, throttle}, auth...)

	return &CloudflareAdapter{
		zones:   cfzones.NewZoneService(opts...),
		records: cfdns.NewRecordService(opts...),
	}, nil
}

func (a *CloudflareAdapter) ProviderName() string { return "cloudflare" }

func (a *CloudflareAdapter) Close() error { return nil }

func (a *CloudflareAdapter) Ping(ctx context.Context) error {
	_, err := a.listZones(ctx)
	return err
}

func (a *CloudflareAdapter) ListZones(ctx context.Context) ([]Zone, error) {
	found, err := a.listZones(ctx)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: list zones: %w", err)
	}

	zones := make([]Zone, 0, len(found))
	for _, z := range found {
		zones = append(zones, Zone{
			ID:          z.ID,
			Name:        z.Name,
			Status:      string(z.Status),
			Nameservers: z.NameServers,
		})
	}

	// Populate record counts
	for i := range zones {
		recs, err := a.listRecords(ctx, zones[i].ID)
		if err == nil {
			zones[i].RecordCount = len(recs)
		}
	}

	return zones, nil
}

func (a *CloudflareAdapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	var params cfzones.ZoneGetParams
	params.ZoneID.Value = zoneID
	z, err := a.zones.Get(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: get zone %s: %w", zoneID, cloudflareError(err))
	}

	recs, err := a.listRecords(ctx, zoneID)
	recordCount := 0
	if err == nil {
		recordCount = len(recs)
	}

	return &Zone{
		ID:          z.ID,
		Name:        z.Name,
		Status:      string(z.Status),
		Nameservers: z.NameServers,
		RecordCount: recordCount,
	}, nil
}

func (a *CloudflareAdapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	cfRecs, err := a.listRecords(ctx, zoneID)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: list records for zone %s: %w", zoneID, err)
	}

	records := make([]Record, 0, len(cfRecs))
	for _, r := range cfRecs {
		records = append(records, Record(r))
	}
	return records, nil
}

func (a *CloudflareAdapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	priority, err := recordPriority(input.Priority)
	if err != nil {
		return nil, err
	}
	name, err := cloudflareIDNA.ToASCII(input.Name)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: record name %q: %w", input.Name, err)
	}

	var body cfdns.RecordNewParamsBody
	body.Type.Value, body.Type.Present = cfdns.RecordNewParamsBodyType(input.Type), input.Type != ""
	body.Name.Value, body.Name.Present = name, name != ""
	body.Content.Value, body.Content.Present = input.Content, input.Content != ""
	body.TTL.Value, body.TTL.Present = cfdns.TTL(input.TTL), input.TTL != 0
	body.Proxied.Value, body.Proxied.Present = input.Proxied, true
	body.Priority.Value, body.Priority.Present = float64(priority), true
	body.Comment.Value, body.Comment.Present = input.Comment, input.Comment != ""
	params := cfdns.RecordNewParams{Body: body}
	params.ZoneID.Value = zoneID

	var resp cloudflareRecordResponse
	if _, err := a.records.New(ctx, params, option.WithResponseBodyInto(&resp)); err != nil {
		return nil, fmt.Errorf("cloudflare: create record: %w", cloudflareError(err))
	}
	r := Record(resp.Result)
	return &r, nil
}

func (a *CloudflareAdapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	priority, err := recordPriority(input.Priority)
	if err != nil {
		return nil, err
	}
	name, err := cloudflareIDNA.ToASCII(input.Name)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: record name %q: %w", input.Name, err)
	}

	// PATCH, with the comment always sent so an empty one clears it.
	var body cfdns.RecordEditParamsBody
	body.Type.Value, body.Type.Present = cfdns.RecordEditParamsBodyType(input.Type), input.Type != ""
	body.Name.Value, body.Name.Present = name, name != ""
	body.Content.Value, body.Content.Present = input.Content, input.Content != ""
	body.TTL.Value, body.TTL.Present = cfdns.TTL(input.TTL), input.TTL != 0
	body.Proxied.Value, body.Proxied.Present = input.Proxied, true
	body.Priority.Value, body.Priority.Present = float64(priority), true
	body.Comment.Value, body.Comment.Present = input.Comment, true
	params := cfdns.RecordEditParams{Body: body}
	params.ZoneID.Value = zoneID

	var resp cloudflareRecordResponse
	if _, err := a.records.Edit(ctx, recordID, params, option.WithResponseBodyInto(&resp)); err != nil {
		return nil, fmt.Errorf("cloudflare: update record %s: %w", recordID, cloudflareError(err))
	}
	r := Record(resp.Result)
	return &r, nil
}

func (a *CloudflareAdapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	var params cfdns.RecordDeleteParams
	params.ZoneID.Value = zoneID
	if _, err := a.records.Delete(ctx, recordID, params); err != nil {
		return fmt.Errorf("cloudflare: delete record %s: %w", recordID, cloudflareError(err))
	}
	return nil
}

func (a *CloudflareAdapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	// Parse BIND data and create records individually.
	inputs, parseErr := ParseBINDRecords(bindData)
	if parseErr != nil {
		return nil, fmt.Errorf("cloudflare: parse bind data: %w", parseErr)
	}

	var created []Record
	for _, inp := range inputs {
		rec, err := a.CreateRecord(ctx, zoneID, inp)
		if err != nil {
			continue // skip records that fail (duplicates, unsupported types)
		}
		created = append(created, *rec)
	}
	return created, nil
}

func (a *CloudflareAdapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	// Use Cloudflare's native zone file export
	var params cfdns.RecordExportParams
	params.ZoneID.Value = zoneID
	var zoneFile []byte
	if _, err := a.records.Export(ctx, params, option.WithResponseBodyInto(&zoneFile)); err != nil {
		return "", fmt.Errorf("cloudflare: export zone %s: %w", zoneID, cloudflareError(err))
	}
	return string(zoneFile), nil
}

func (a *CloudflareAdapter) listZones(ctx context.Context) ([]cfzones.Zone, error) {
	return cloudflareListAll[cfzones.Zone](cloudflareZonesPerPage, func(opts ...option.RequestOption) error {
		_, err := a.zones.List(ctx, cfzones.ZoneListParams{}, opts...)
		return err
	})
}

func (a *CloudflareAdapter) listRecords(ctx context.Context, zoneID string) ([]cloudflareRecord, error) {
	var params cfdns.RecordListParams
	params.ZoneID.Value = zoneID
	return cloudflareListAll[cloudflareRecord](cloudflareRecordsPerPage, func(opts ...option.RequestOption) error {
		_, err := a.records.List(ctx, params, opts...)
		return err
	})
}

// cloudflareRecord is decoded from the raw response. The SDK's RecordResponse
// union always resolves to its A record variant, which has no priority, so
// MX, SRV and URI records would come back at priority 0. Field order matches
// Record so one converts to the other.
type cloudflareRecord struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
	Proxied  bool   `json:"proxied"`
	Comment  string `json:"comment"`
}

type cloudflareRecordResponse struct {
	Result cloudflareRecord `json:"result"`
}

// cloudflarePage is one page of a list response. The SDK's page type has no
// total_pages, and its auto-pager fetches later pages without the caller's
// context.
type cloudflarePage[T any] struct {
	Result     []T `json:"result"`
	ResultInfo struct {
		TotalPages int `json:"total_pages"`
		TotalCount int `json:"total_count"`
		PerPage    int `json:"per_page"`
	} `json:"result_info"`
}

// cloudflareListAll fetches every page of a list endpoint. It stops at
// total_pages, falling back to total_count and per_page when it is omitted.
func cloudflareListAll[T any](perPage int, list func(opts ...option.RequestOption) error) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var p cloudflarePage[T]
		err := list(
			option.WithQuery("page", strconv.Itoa(page)),
			option.WithQuery("per_page", strconv.Itoa(perPage)),
			option.WithResponseBodyInto(&p),
		)
		if err != nil {
			return nil, cloudflareError(err)
		}
		all = append(all, p.Result...)
		totalPages := p.ResultInfo.TotalPages
		if totalPages == 0 && p.ResultInfo.TotalCount > 0 && p.ResultInfo.PerPage > 0 {
			totalPages = 1 + (p.ResultInfo.TotalCount-1)/p.ResultInfo.PerPage
		}
		if page >= totalPages {
			return all, nil
		}
	}
}

// cloudflareAPIError reports an API failure as the messages Cloudflare sent,
// "An identical record already exists. (81058)", as cloudflare-go v0 did. The
// SDK's own text adds the request URL and the raw body, which the UI shows.
type cloudflareAPIError struct {
	err *cfdns.Error
}

func (e *cloudflareAPIError) Error() string {
	msgs := make([]string, 0, len(e.err.Errors))
	for _, d := range e.err.Errors {
		if d.Message == "" && d.Code == 0 {
			continue
		}
		m := d.Message
		if d.Code != 0 {
			m += fmt.Sprintf(" (%d)", d.Code)
		}
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		return fmt.Sprintf("HTTP %d %s", e.err.StatusCode, http.StatusText(e.err.StatusCode))
	}
	return strings.Join(msgs, ", ")
}

func (e *cloudflareAPIError) Unwrap() error { return e.err }

func cloudflareError(err error) error {
	var apiErr *cfdns.Error
	if errors.As(err, &apiErr) {
		return &cloudflareAPIError{err: apiErr}
	}
	return err
}
