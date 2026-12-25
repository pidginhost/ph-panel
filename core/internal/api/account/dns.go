package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var supportedRecordTypes = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "MX": true,
	"TXT": true, "NS": true, "SRV": true, "CAA": true,
}

// nameValuedRecordTypes are the types whose entire RDATA is a domain
// name. SRV is handled separately because only its final target field
// is a name. TXT and CAA carry dots inside opaque payloads (SPF, DKIM,
// CA identifiers) that must survive untouched.
var nameValuedRecordTypes = map[string]bool{
	"CNAME": true, "MX": true, "NS": true,
}

// isApexOwner reports whether a record owner names the zone apex: "@",
// the empty name, or the zone name with or without its trailing dot.
func isApexOwner(name, zone string) bool {
	n := strings.TrimSpace(name)
	return n == "" || n == "@" || strings.EqualFold(strings.TrimSuffix(n, "."), strings.TrimSuffix(zone, "."))
}

// isPanelManagedRecord reports whether customers may not write a record:
// the zone's own NS set comes from the fleet nameserver setting and its SOA
// from the zone row, so tenant copies would only shadow them.
func isPanelManagedRecord(recType, name, zone string) bool {
	t := strings.ToUpper(recType)
	return t == "SOA" || (t == "NS" && isApexOwner(name, zone))
}

func respondApexManaged(w http.ResponseWriter) {
	httputil.RespondErrorDetail(w, http.StatusUnprocessableEntity, "apex_managed",
		"apex NS and SOA records are managed by the panel")
}

type dnsRecordRequest struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Content  string `json:"content"`
	TTL      int    `json:"ttl"`
	Priority *int   `json:"priority"`
	Comment  string `json:"comment"`
}

// normalizeRecordContent makes a multi-label domain-name value absolute.
//
// Zone-file rules say an unqualified name is relative to the origin, so
// "ns1.example.net" in the example.com zone means
// "ns1.example.net.example.com." — almost never what an operator typing
// an external nameserver into a hosting panel intends, and the resulting
// lame delegation gives no clue where it went wrong. Every comparable
// panel resolves the ambiguity the same way: a value carrying a dot is
// absolute. A single label ("www", "ns1") stays relative, which is both
// unambiguous and the one case where relative is what people mean.
func normalizeRecordContent(recType, content string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return content
	}
	if recType == "SRV" {
		fields := strings.Fields(trimmed)
		fields[len(fields)-1] = normalizeDomainName(fields[len(fields)-1])
		return strings.Join(fields, " ")
	}
	if !nameValuedRecordTypes[recType] {
		return content
	}
	return normalizeDomainName(trimmed)
}

func normalizeDomainName(name string) string {
	trimmed := strings.TrimSpace(name)
	if strings.HasSuffix(trimmed, ".") || !strings.Contains(trimmed, ".") {
		return trimmed
	}
	return trimmed + "."
}

func applyDNSRecordUpdate(rec *models.DnsRecord, req dnsRecordRequest) {
	if req.Type != "" {
		rec.Type = req.Type
	}
	if req.Name != "" {
		rec.Name = req.Name
	}
	if req.Content != "" {
		rec.Content = req.Content
	}
	rec.Content = normalizeRecordContent(rec.Type, rec.Content)
	if req.TTL > 0 {
		rec.TTL = req.TTL
	}
	switch {
	case req.Priority != nil:
		rec.Priority = *req.Priority
	case rec.Type != "MX" && rec.Type != "SRV":
		rec.Priority = 0
	}
	rec.Comment = req.Comment
	// An edit hands the record to the tenant for good: the mail DNS
	// automation only rewrites rows it still owns.
	rec.Managed = false
}

// ---------------------------------------------------------------------------
// Zone endpoints
// ---------------------------------------------------------------------------

// ListDNSZones returns all DNS zones for the account's domains.
func (h *Handler) ListDNSZones(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if accountID == uuid.Nil {
		httputil.RespondError(w, http.StatusForbidden, "account_required")
		return
	}

	domains, err := h.domains.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domains_list_failed")
		return
	}

	if len(domains) == 0 {
		httputil.RespondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	domainIDs := make([]uuid.UUID, len(domains))
	domainMap := make(map[uuid.UUID]string, len(domains))
	for i, d := range domains {
		domainIDs[i] = d.ID
		domainMap[d.ID] = d.Name
	}

	zones, err := h.dnsZones.ListByDomainIDs(r.Context(), domainIDs)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "zones_list_failed")
		return
	}

	// Build zone map for record counts
	type zoneResponse struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Status      string   `json:"status"`
		Nameservers []string `json:"nameservers"`
		RecordCount int      `json:"record_count"`
	}

	// Index existing zones by domain_id
	zoneByDomain := make(map[uuid.UUID]*models.DnsZone, len(zones))
	for i := range zones {
		zoneByDomain[zones[i].DomainID] = &zones[i]
	}

	var result []zoneResponse
	for _, d := range domains {
		if !mw.HasDomainScope(r.Context(), d.ID, false) {
			continue
		}
		z := zoneByDomain[d.ID]
		entry := zoneResponse{
			ID:          d.ID.String(), // Use domain ID as zone ID for API consistency
			Name:        d.Name,
			Status:      "active",
			Nameservers: []string{},
		}
		if z != nil {
			entry.Status = z.Status
			if len(z.Nameservers) > 0 {
				entry.Nameservers = z.Nameservers
			}
			count, _ := h.dnsRecords.CountByZone(r.Context(), z.ID)
			entry.RecordCount = count
		}
		result = append(result, entry)
	}

	if result == nil {
		result = []zoneResponse{}
	}
	httputil.RespondJSON(w, http.StatusOK, result)
}

// GetDNSZone returns or auto-creates the zone for a domain.
func (h *Handler) GetDNSZone(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, false)
	if !ok {
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	count, _ := h.dnsRecords.CountByZone(r.Context(), zone.ID)

	ns := []string{}
	if len(zone.Nameservers) > 0 {
		ns = zone.Nameservers
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"id":           domain.ID.String(),
		"name":         domain.Name,
		"status":       zone.Status,
		"nameservers":  ns,
		"record_count": count,
		"soa": map[string]interface{}{
			"admin_email": zone.AdminEmail,
			"serial":      zone.Serial,
			"refresh":     zone.Refresh,
			"retry":       zone.Retry,
			"expire":      zone.Expire,
			"minimum_ttl": zone.MinimumTTL,
		},
	})
}

// ---------------------------------------------------------------------------
// Record endpoints
// ---------------------------------------------------------------------------

// ListDNSRecords returns all records in a domain's zone.
func (h *Handler) ListDNSRecords(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, false)
	if !ok {
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	records, err := h.dnsRecords.ListByZone(r.Context(), zone.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "records_list_failed")
		return
	}
	if records == nil {
		records = []models.DnsRecord{}
	}

	httputil.RespondJSON(w, http.StatusOK, records)
}

// CreateDNSRecord adds a new record to a domain's zone.
func (h *Handler) CreateDNSRecord(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, true)
	if !ok {
		return
	}

	var req dnsRecordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	req.Type = strings.ToUpper(req.Type)
	if isPanelManagedRecord(req.Type, req.Name, domain.Name) {
		respondApexManaged(w)
		return
	}
	if !supportedRecordTypes[req.Type] {
		httputil.RespondError(w, http.StatusBadRequest, "unsupported_record_type")
		return
	}
	if req.Name == "" || req.Content == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name_and_content_required")
		return
	}
	if !validateCAARecord(w, req.Type, req.Content) {
		return
	}
	if req.TTL <= 0 {
		req.TTL = 3600
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	rec := &models.DnsRecord{
		ZoneID:  zone.ID,
		Type:    req.Type,
		Name:    req.Name,
		Content: normalizeRecordContent(req.Type, req.Content),
		TTL:     req.TTL,
		Comment: req.Comment,
	}
	if req.Priority != nil {
		rec.Priority = *req.Priority
	}
	var err error
	if rec.Type == "CAA" {
		err = h.caa.CreateTenantRecord(r.Context(), rec)
	} else {
		err = h.dnsRecords.Create(r.Context(), rec)
		if err == nil {
			h.bumpSerial(r.Context(), zone.ID)
		}
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "record_create_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "dns_record", rec.ID.String(), nil)
	h.emitDnsChanged(r.Context(), domain)

	httputil.RespondJSON(w, http.StatusCreated, rec)
}

// UpdateDNSRecord modifies an existing record.
func (h *Handler) UpdateDNSRecord(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, true)
	if !ok {
		return
	}

	recordID, err := uuid.Parse(chi.URLParam(r, "recordID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_record_id")
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	rec, err := h.dnsRecords.FindByID(r.Context(), recordID)
	if err != nil || rec == nil {
		httputil.RespondError(w, http.StatusNotFound, "record_not_found")
		return
	}
	if rec.ZoneID != zone.ID {
		httputil.RespondError(w, http.StatusNotFound, "record_not_in_zone")
		return
	}

	var req dnsRecordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	req.Type = strings.ToUpper(req.Type)
	// Checked on both sides: an apex NS may not be moved away, and no
	// record may become one.
	next := *rec
	applyDNSRecordUpdate(&next, req)
	if isPanelManagedRecord(rec.Type, rec.Name, domain.Name) || isPanelManagedRecord(next.Type, next.Name, domain.Name) {
		respondApexManaged(w)
		return
	}
	if req.Type != "" && !supportedRecordTypes[req.Type] {
		httputil.RespondError(w, http.StatusBadRequest, "unsupported_record_type")
		return
	}
	if !validateCAARecord(w, next.Type, next.Content) {
		return
	}
	wasCAA := strings.EqualFold(rec.Type, "CAA")
	rec = &next

	if wasCAA || strings.EqualFold(rec.Type, "CAA") {
		err = h.caa.Mutate(r.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
			return records.Update(r.Context(), rec)
		})
	} else {
		err = h.dnsRecords.Update(r.Context(), rec)
		if err == nil {
			h.bumpSerial(r.Context(), zone.ID)
		}
	}
	if err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "record_already_exists")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "record_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "dns_record", rec.ID.String(), nil)
	h.emitDnsChanged(r.Context(), domain)

	httputil.RespondJSON(w, http.StatusOK, rec)
}

// DeleteDNSRecord removes a record from a domain's zone.
func (h *Handler) DeleteDNSRecord(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, true)
	if !ok {
		return
	}

	recordID, err := uuid.Parse(chi.URLParam(r, "recordID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_record_id")
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	rec, err := h.dnsRecords.FindByID(r.Context(), recordID)
	if err != nil || rec == nil {
		httputil.RespondError(w, http.StatusNotFound, "record_not_found")
		return
	}
	if rec.ZoneID != zone.ID {
		httputil.RespondError(w, http.StatusNotFound, "record_not_in_zone")
		return
	}
	if isPanelManagedRecord(rec.Type, rec.Name, domain.Name) {
		respondApexManaged(w)
		return
	}

	if strings.EqualFold(rec.Type, "CAA") {
		err = h.caa.Mutate(r.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
			if err := records.OmitManagedCAA(r.Context(), recordID); err != nil {
				return err
			}
			return records.Delete(r.Context(), recordID)
		})
	} else {
		err = h.dnsRecords.Delete(r.Context(), recordID)
		if err == nil {
			h.bumpSerial(r.Context(), zone.ID)
		}
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "record_delete_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "dns_record", recordID.String(), nil)
	h.emitDnsChanged(r.Context(), domain)

	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// Import / Export
// ---------------------------------------------------------------------------

// ExportDNSZone exports all records in BIND zone file format.
func (h *Handler) ExportDNSZone(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, false)
	if !ok {
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	records, err := h.dnsRecords.ListByZone(r.Context(), zone.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "records_list_failed")
		return
	}

	bindData := exportRecordsToBIND(domain.Name, records)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"bind_data": bindData})
}

// ImportDNSZone imports records from BIND zone file format.
func (h *Handler) ImportDNSZone(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.loadDomainForDNS(w, r, true)
	if !ok {
		return
	}

	var req struct {
		BindData string `json:"bind_data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.BindData == "" {
		httputil.RespondError(w, http.StatusBadRequest, "bind_data_required")
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	parsed, err := parseBINDRecords(req.BindData)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "bind_parse_failed")
		return
	}

	type skippedRecord struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Content string `json:"content"`
		Reason  string `json:"reason"`
	}
	skipped := []skippedRecord{}
	toImport := make([]parsedRecord, 0, len(parsed))
	for _, p := range parsed {
		if isPanelManagedRecord(p.Type, p.Name, domain.Name) {
			skipped = append(skipped, skippedRecord{
				Type: p.Type, Name: p.Name, Content: p.Content,
				Reason: "apex NS/SOA managed by the panel",
			})
			continue
		}
		// The line parser takes any word as a type, so the continuation
		// lines of a multi-line SOA land here too.
		if !supportedRecordTypes[p.Type] {
			skipped = append(skipped, skippedRecord{
				Type: p.Type, Name: p.Name, Content: p.Content,
				Reason: "unsupported record type",
			})
			continue
		}
		if p.Type == "CAA" {
			if err := service.ValidateCAA(p.Content); err != nil {
				skipped = append(skipped, skippedRecord{
					Type: p.Type, Name: p.Name, Content: p.Content,
					Reason: "invalid CAA record: " + err.Error(),
				})
				continue
			}
		}
		toImport = append(toImport, p)
	}

	// The import replaces every customer record in one transaction; the
	// panel-managed apex NS and SOA rows stay as they are.
	var imported []models.DnsRecord
	err = h.caa.Mutate(r.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
		existing, err := records.ListByZone(r.Context(), zone.ID)
		if err != nil {
			return fmt.Errorf("listing records: %w", err)
		}
		for _, rec := range existing {
			if isPanelManagedRecord(rec.Type, rec.Name, domain.Name) {
				continue
			}
			if err := records.Delete(r.Context(), rec.ID); err != nil {
				return fmt.Errorf("deleting record %s: %w", rec.ID, err)
			}
		}
		for _, p := range toImport {
			rec := &models.DnsRecord{
				ZoneID:   zone.ID,
				Type:     p.Type,
				Name:     p.Name,
				Content:  p.Content,
				TTL:      p.TTL,
				Priority: p.Priority,
			}
			if err := records.Create(r.Context(), rec); err != nil {
				return fmt.Errorf("creating %s record %s: %w", p.Type, p.Name, err)
			}
			imported = append(imported, *rec)
		}
		return nil
	})
	if err != nil {
		slog.Error("dns zone import failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "zone_import_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "dns_import", domain.ID.String(), nil)
	h.emitDnsChanged(r.Context(), domain)

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"imported": len(imported),
		"records":  imported,
		"skipped":  skipped,
	})
}

// emitDnsChanged fires EventDomainDnsChanged so AgentPushHooks.
// onDomainDnsChanged can propagate the refreshed record set via a
// targeted Domain UPDATE. Kept as a method so every record handler
// emits the same shape without duplicating the Event literal.
func (h *Handler) emitDnsChanged(ctx context.Context, domain *models.Domain) {
	if h.events == nil || domain == nil {
		return
	}
	h.events.Emit(ctx, service.Event{
		Type: service.EventDomainDnsChanged, AccountID: domain.AccountID,
		Domain: domain,
	})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// loadDomainForDNS parses domainID, verifies ownership, checks scope.
func (h *Handler) loadDomainForDNS(w http.ResponseWriter, r *http.Request, write bool) (*models.Domain, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if accountID == uuid.Nil {
		httputil.RespondError(w, http.StatusForbidden, "account_required")
		return nil, false
	}

	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return nil, false
	}

	if !mw.HasDomainScope(r.Context(), domainID, write) {
		httputil.RespondError(w, http.StatusForbidden, "insufficient_scope")
		return nil, false
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, false
	}
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, false
	}

	return domain, true
}

// bumpSerial increments the zone SOA serial after a record change. The
// record is already persisted, so a failure here must not fail the
// request, but it must not be swallowed either: panel-managed secondaries
// compare the SOA serial on AXFR, so a stale serial silently stops them
// pulling the change. Log it loudly for operator follow-up.
func (h *Handler) bumpSerial(ctx context.Context, zoneID uuid.UUID) {
	if err := h.dnsZones.IncrementSerial(ctx, zoneID); err != nil {
		slog.Error("dns zone serial bump failed; secondaries may not pull the change",
			"zone_id", zoneID, "error", err)
	}
}

// getOrCreateZone returns the domain's zone, creating it when missing. On
// failure it writes the error response and returns false.
func (h *Handler) getOrCreateZone(w http.ResponseWriter, r *http.Request, domain *models.Domain) (*models.DnsZone, bool) {
	zone, err := h.zoneCreator.EnsureZone(r.Context(), domain)
	if errors.Is(err, service.ErrFleetNameserversUnset) {
		httputil.RespondError(w, http.StatusServiceUnavailable, "dns_setup_required")
		return nil, false
	}
	if errors.Is(err, service.ErrDomainRemoved) {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, false
	}
	if errors.Is(err, service.ErrDomainNameTooLong) {
		respondDomainNameError(w, err)
		return nil, false
	}
	if respondZoneAdmission(w, err) {
		return nil, false
	}
	if err != nil {
		slog.Error("dns zone get or create failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "zone_get_failed")
		return nil, false
	}
	if h.caa != nil && r.Method == http.MethodGet {
		changed, err := h.caa.SeedZone(r.Context(), zone.ID)
		if err != nil {
			slog.Error("seed zone CAA records", "zone_id", zone.ID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "zone_get_failed")
			return nil, false
		}
		if changed {
			zone.Serial++
		}
	}
	return zone, true
}

// ---------------------------------------------------------------------------
// BIND format helpers (minimal inline implementation)
// ---------------------------------------------------------------------------

func exportRecordsToBIND(zoneName string, records []models.DnsRecord) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "; Zone file for %s\n", zoneName)
	sb.WriteString("; Exported by PH Panel\n")
	fmt.Fprintf(&sb, "$ORIGIN %s.\n\n", zoneName)

	for _, r := range records {
		name := r.Name
		if name == "" || name == "@" {
			name = "@"
		}
		switch r.Type {
		case "MX", "SRV":
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %d %s\n", name, r.TTL, r.Type, r.Priority, r.Content)
		case "TXT":
			content := r.Content
			if !strings.HasPrefix(content, "\"") {
				content = fmt.Sprintf("%q", content)
			}
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %s\n", name, r.TTL, r.Type, content)
		default:
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %s\n", name, r.TTL, r.Type, r.Content)
		}
	}
	return sb.String()
}

type parsedRecord struct {
	Type     string
	Name     string
	Content  string
	TTL      int
	Priority int
}

func parseBINDRecords(bindData string) ([]parsedRecord, error) {
	var records []parsedRecord
	for _, line := range strings.Split(bindData, "\n") {
		line = strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "$") {
			continue
		}
		rec, err := parseBINDLine(line)
		if err != nil {
			continue // skip unparseable
		}
		records = append(records, rec)
	}
	return records, nil
}

func parseBINDLine(line string) (parsedRecord, error) {
	line = stripBINDComment(line)
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return parsedRecord{}, fmt.Errorf("too few fields")
	}

	var (
		name    string
		ttl     int
		recType string
		idx     int
	)

	name = fields[0]
	idx = 1

	if idx < len(fields) {
		if v, err := strconv.Atoi(fields[idx]); err == nil {
			ttl = v
			idx++
		}
	}
	if idx < len(fields) && strings.EqualFold(fields[idx], "IN") {
		idx++
	}
	if idx >= len(fields) {
		return parsedRecord{}, fmt.Errorf("no record type")
	}

	recType = strings.ToUpper(fields[idx])
	idx++
	if idx >= len(fields) {
		return parsedRecord{}, fmt.Errorf("no content")
	}

	var priority int
	if recType == "MX" || recType == "SRV" {
		if v, err := strconv.Atoi(fields[idx]); err == nil {
			priority = v
			idx++
		}
	}

	content := strings.Join(fields[idx:], " ")
	switch recType {
	case "CAA":
		// Only split the header. Spaces and tabs in CAA values are data.
		for _, field := range fields[:idx] {
			_, line, _ = strings.Cut(line, field)
		}
		content = strings.TrimLeft(line, " \t")
	case "TXT":
		content = strings.Trim(content, "\"")
	}
	if ttl == 0 {
		ttl = 3600
	}

	return parsedRecord{
		Type:     recType,
		Name:     name,
		Content:  content,
		TTL:      ttl,
		Priority: priority,
	}, nil
}

// A comment starts outside quotes after a blank. Keep adjacent unquoted
// semicolons in the data so CAA validation reports ambiguous input.
func stripBINDComment(line string) string {
	quoted := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case ';':
			if !quoted && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
				return line[:i-1]
			}
		}
	}
	return line
}
