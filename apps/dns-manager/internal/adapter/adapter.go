package adapter

import "context"

// Zone represents a DNS zone (domain).
type Zone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`        // e.g. "example.com"
	Status      string   `json:"status"`      // active, pending, etc.
	Nameservers []string `json:"nameservers"` // assigned nameservers
	RecordCount int      `json:"record_count"`
}

// Record represents a single DNS record.
type Record struct {
	ID       string `json:"id"`
	Type     string `json:"type"`     // A, AAAA, CNAME, MX, TXT, NS, SRV, CAA, SOA
	Name     string `json:"name"`     // subdomain or @ for root
	Content  string `json:"content"`  // IP, hostname, text value, etc.
	TTL      int    `json:"ttl"`      // time-to-live in seconds
	Priority int    `json:"priority"` // used by MX, SRV
	Proxied  bool   `json:"proxied"`  // Cloudflare-specific proxy status
	Comment  string `json:"comment"`
}

// RecordInput is the payload for creating or updating a record.
type RecordInput struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Priority int    `json:"priority"`
	Proxied  bool   `json:"proxied,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// SupportedRecordTypes lists the DNS record types the app handles.
var SupportedRecordTypes = []string{
	"A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV", "CAA", "SOA",
}

// SkippedRecord is a zone file record that cannot be imported, with the reason.
type SkippedRecord struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Reason  string `json:"reason"`
}

// ImportPreview tells what an import would do. Replaces is true when it deletes
// the zone's current records first. Counted is false when the provider cannot
// tell the numbers and the skipped records.
type ImportPreview struct {
	Replaces bool            `json:"replaces"`
	Counted  bool            `json:"counted"`
	Import   int             `json:"import"`
	Replace  int             `json:"replace"`
	Skipped  []SkippedRecord `json:"skipped"`
}

// ImportPreviewer is implemented by adapters whose import replaces the zone.
// The others only add records.
type ImportPreviewer interface {
	PreviewImport(ctx context.Context, zoneID string, bindData string) (*ImportPreview, error)
}

// PreviewImport asks a for a preview. An adapter without one only adds records.
func PreviewImport(ctx context.Context, a DNSAdapter, zoneID, bindData string) (*ImportPreview, error) {
	if p, ok := a.(ImportPreviewer); ok {
		return p.PreviewImport(ctx, zoneID, bindData)
	}
	return &ImportPreview{}, nil
}

// DNSAdapter defines the interface for all DNS provider operations.
type DNSAdapter interface {
	// ListZones returns all zones accessible by this connection.
	ListZones(ctx context.Context) ([]Zone, error)

	// GetZone returns details for a single zone.
	GetZone(ctx context.Context, zoneID string) (*Zone, error)

	// ListRecords returns all records in a zone.
	ListRecords(ctx context.Context, zoneID string) ([]Record, error)

	// CreateRecord adds a new record to a zone.
	CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error)

	// UpdateRecord modifies an existing record.
	UpdateRecord(ctx context.Context, zoneID string, recordID string, input RecordInput) (*Record, error)

	// DeleteRecord removes a record from a zone.
	DeleteRecord(ctx context.Context, zoneID string, recordID string) error

	// ImportZone imports records from BIND zone file format.
	ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error)

	// ExportZone exports all records in BIND zone file format.
	ExportZone(ctx context.Context, zoneID string) (string, error)

	// ProviderName returns the adapter's provider identifier.
	ProviderName() string

	// Close releases any resources held by the adapter.
	Close() error

	// Ping verifies the connection to the provider is working.
	Ping(ctx context.Context) error
}
