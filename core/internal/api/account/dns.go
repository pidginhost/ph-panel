package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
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
	n := service.DNSOwnerName(name)
	return n == "" || n == "@" || strings.EqualFold(strings.TrimSuffix(n, "."), strings.TrimSuffix(zone, "."))
}

// isPanelManagedRecord reports whether customers may not write a record:
// the zone's own NS set comes from the fleet nameserver setting and its SOA
// from the zone row, so tenant copies would only shadow them.
func isPanelManagedRecord(recType, name, zone string) bool {
	t := strings.ToUpper(recType)
	return t == "SOA" || (t == "NS" && isApexOwner(name, zone))
}

// nameserverOwners reads the fleet nameserver names inside zone, or answers
// the request and returns false.
func (h *Handler) nameserverOwners(w http.ResponseWriter, r *http.Request, zone string) (map[string]bool, bool) {
	owners, err := service.FleetNameserverOwners(r.Context(), h.dnsRecords.Query(), zone)
	if err != nil {
		slog.Error("load fleet nameservers failed", "zone", zone, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "zone_get_failed")
		return nil, false
	}
	return owners, true
}

func respondNameserverRecord(w http.ResponseWriter) {
	httputil.RespondErrorDetail(w, http.StatusConflict, "nameserver_record",
		"this name is one of the panel's nameservers; its records cannot be changed here")
}

func respondApexManaged(w http.ResponseWriter) {
	httputil.RespondErrorDetail(w, http.StatusUnprocessableEntity, "apex_managed",
		"apex NS and SOA records are managed by the panel")
}

// respondDNSRecordError answers a record the nameserver would refuse.
func respondDNSRecordError(w http.ResponseWriter, err error) {
	code := "invalid_record_content"
	var refused *service.DNSRecordError
	if errors.As(err, &refused) {
		code = refused.Code
	}
	httputil.RespondErrorDetail(w, http.StatusUnprocessableEntity, code, err.Error())
}

type dnsRecordRequest struct {
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Content  string  `json:"content"`
	TTL      int     `json:"ttl"`
	Priority *int    `json:"priority"`
	Comment  *string `json:"comment"`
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
	if (recType != "SRV" && !nameValuedRecordTypes[recType]) || strings.ContainsAny(content, "\r\n") {
		return content
	}
	fields := service.DNSDataFields(content)
	if len(fields) == 0 {
		return content
	}
	target := fields[len(fields)-1]
	if strings.Contains(target, ".") && !strings.HasSuffix(target, ".") {
		fields[len(fields)-1] += "."
	}
	return strings.Join(fields, " ")
}

func applyDNSRecordUpdate(rec *models.DnsRecord, req dnsRecordRequest) {
	typeChanged := req.Type != "" && req.Type != rec.Type
	contentChanged := req.Content != "" && req.Content != rec.Content
	if typeChanged {
		rec.Type = req.Type
	}
	if req.Name != "" {
		rec.Name = req.Name
	}
	if req.Content != "" {
		rec.Content = req.Content
	}
	if typeChanged || contentChanged {
		rec.Content = normalizeRecordContent(rec.Type, rec.Content)
	}
	if req.TTL > 0 {
		rec.TTL = req.TTL
	}
	switch {
	case req.Priority != nil:
		if !typeChanged && !contentChanged {
			rec.Content = service.DNSContentWithoutPriority(rec)
		}
		rec.Priority = *req.Priority
	case typeChanged && rec.Type != "MX" && rec.Type != "SRV":
		rec.Priority = 0
	}
	if req.Comment != nil {
		rec.Comment = *req.Comment
	}
	// An edit hands the record to the tenant for good: the mail DNS
	// automation only rewrites rows it still owns.
	rec.Managed = false
}

// checkDNSRecordUpdate checks the parts of old that next changes. A row from
// before the checks stays editable in its other parts, as it is spelled.
func checkDNSRecordUpdate(old, next *models.DnsRecord, zone string) error {
	renamed := next.Name != old.Name
	if renamed {
		if err := service.NormalizeDNSRecordName(next, zone); err != nil {
			return err
		}
	}
	if next.TTL != old.TTL {
		if err := service.ValidateDNSRecordTTL(next.TTL); err != nil {
			return err
		}
	}
	return service.ValidateDNSRecordEdit(old, next, zone)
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

// GetDNSZone returns the zone of a domain. A hosting domain gets one on first
// use, a static site only from an owner.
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
	nameservers, ok := h.nameserverOwners(w, r, domain.Name)
	if !ok {
		return
	}
	if service.IsNameserverRecord(nameservers, req.Name, domain.Name) {
		respondNameserverRecord(w)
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

	rec := &models.DnsRecord{
		Type:    req.Type,
		Name:    req.Name,
		Content: normalizeRecordContent(req.Type, req.Content),
		TTL:     req.TTL,
	}
	if req.Comment != nil {
		rec.Comment = *req.Comment
	}
	if req.Priority != nil {
		rec.Priority = *req.Priority
	}
	err := service.NormalizeDNSRecord(rec, domain.Name)
	if err != nil {
		respondDNSRecordError(w, err)
		return
	}
	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}
	rec.ZoneID = zone.ID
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
	nameservers, ok := h.nameserverOwners(w, r, domain.Name)
	if !ok {
		return
	}
	if service.IsNameserverRecord(nameservers, rec.Name, domain.Name) || service.IsNameserverRecord(nameservers, next.Name, domain.Name) {
		respondNameserverRecord(w)
		return
	}
	if next.Type != rec.Type && !supportedRecordTypes[next.Type] {
		httputil.RespondError(w, http.StatusBadRequest, "unsupported_record_type")
		return
	}
	if (next.Type != rec.Type || next.Content != rec.Content) && !validateCAARecord(w, next.Type, next.Content) {
		return
	}
	if err := checkDNSRecordUpdate(rec, &next, domain.Name); err != nil {
		respondDNSRecordError(w, err)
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
	nameservers, ok := h.nameserverOwners(w, r, domain.Name)
	if !ok {
		return
	}
	// A CNAME written before its name joined the fleet takes the place of the
	// nameserver's address, so removing it is the way to repair the zone.
	if service.IsNameserverRecord(nameservers, rec.Name, domain.Name) && !strings.EqualFold(rec.Type, "CNAME") {
		respondNameserverRecord(w)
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

type skippedDNSRecord struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Reason  string `json:"reason"`
}

type dnsImportRequest struct {
	BindData string `json:"bind_data"`
	// Older managers import without a preview.
	ExpectedReplace *int `json:"expected_replace"`
}

func replaceableDNSRecords(records []models.DnsRecord, zone string, nameservers map[string]bool) []models.DnsRecord {
	return slices.DeleteFunc(records, func(rec models.DnsRecord) bool {
		return isPanelManagedRecord(rec.Type, rec.Name, zone) || service.IsNameserverRecord(nameservers, rec.Name, zone)
	})
}

// dnsImport is a read import: the records the zone can take and those it
// cannot, with the reason.
type dnsImport struct {
	domain      *models.Domain
	nameservers map[string]bool
	records     []models.DnsRecord
	skipped     []skippedDNSRecord
}

// readDNSImport reads an import request into req and sorts its records.
func (h *Handler) readDNSImport(w http.ResponseWriter, r *http.Request, req *dnsImportRequest) (*dnsImport, bool) {
	domain, ok := h.loadDomainForDNS(w, r, true)
	if !ok {
		return nil, false
	}

	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return nil, false
	}
	if req.BindData == "" {
		httputil.RespondError(w, http.StatusBadRequest, "bind_data_required")
		return nil, false
	}

	nameservers, ok := h.nameserverOwners(w, r, domain.Name)
	if !ok {
		return nil, false
	}
	in := &dnsImport{domain: domain, nameservers: nameservers, skipped: []skippedDNSRecord{}}
	for _, p := range cpanel.ParseZoneFile(domain.Name, strings.Split(req.BindData, "\n")) {
		rec, reason := importableDNSRecord(p, domain.Name, nameservers)
		if reason != "" {
			in.skipped = append(in.skipped, skippedDNSRecord{Type: p.Type, Name: p.Name, Content: p.Content, Reason: reason})
			continue
		}
		in.records = append(in.records, rec)
	}
	return in, true
}

// PreviewDNSImport tells what an import would add, delete and skip, and changes nothing.
func (h *Handler) PreviewDNSImport(w http.ResponseWriter, r *http.Request) {
	in, ok := h.readDNSImport(w, r, &dnsImportRequest{})
	if !ok {
		return
	}
	zone, err := h.dnsZones.FindByDomainID(r.Context(), in.domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
		return
	}
	replace := 0
	if zone != nil {
		existing, err := h.dnsRecords.ListByZone(r.Context(), zone.ID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "records_list_failed")
			return
		}
		replace = len(replaceableDNSRecords(existing, in.domain.Name, in.nameservers))
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"import":  len(in.records),
		"replace": replace,
		"skipped": in.skipped,
	})
}

// ImportDNSZone imports records from BIND zone file format.
func (h *Handler) ImportDNSZone(w http.ResponseWriter, r *http.Request) {
	var req dnsImportRequest
	in, ok := h.readDNSImport(w, r, &req)
	if !ok {
		return
	}
	domain := in.domain
	// Replacing everything with nothing would only delete the zone's records.
	if len(in.records) == 0 {
		httputil.RespondErrorData(w, http.StatusUnprocessableEntity, "no_importable_records",
			map[string]any{"skipped": in.skipped})
		return
	}

	zone, ok := h.getOrCreateZone(w, r, domain)
	if !ok {
		return
	}

	// The import replaces every customer record in one transaction; the
	// panel-managed apex NS and SOA rows and the fleet nameservers' records
	// stay as they are.
	changed := errors.New("DNS replacement count changed")
	var imported []models.DnsRecord
	err := h.caa.Mutate(r.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
		existing, err := records.ListByZone(r.Context(), zone.ID)
		if err != nil {
			return fmt.Errorf("listing records: %w", err)
		}
		replace := replaceableDNSRecords(existing, domain.Name, in.nameservers)
		if req.ExpectedReplace != nil && len(replace) != *req.ExpectedReplace {
			return changed
		}
		for _, rec := range replace {
			if err := records.Delete(r.Context(), rec.ID); err != nil {
				return fmt.Errorf("deleting record %s: %w", rec.ID, err)
			}
		}
		for _, rec := range in.records {
			rec.ZoneID = zone.ID
			if err := records.Create(r.Context(), &rec); err != nil {
				return fmt.Errorf("creating %s record %s: %w", rec.Type, rec.Name, err)
			}
			imported = append(imported, rec)
		}
		return nil
	})
	if errors.Is(err, changed) {
		httputil.RespondError(w, http.StatusConflict, "dns_import_changed")
		return
	}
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
		"skipped":  in.skipped,
	})
}

// importableDNSRecord turns a zone file record into a row, or says why it
// cannot be imported.
func importableDNSRecord(p cpanel.ParsedZoneRecord, zone string, nameservers map[string]bool) (rec models.DnsRecord, reason string) {
	name := "@"
	if p.Name != "@" {
		// The parser's names are relative even if they end in the zone's name.
		name = p.Name + "." + zone + "."
	}
	switch {
	case isPanelManagedRecord(p.Type, p.Name, zone):
		return rec, "apex NS/SOA managed by the panel"
	case service.IsNameserverRecord(nameservers, name, zone):
		return rec, service.NameserverRecordSkipped
	case p.Problem != "":
		return rec, p.Problem
	case !supportedRecordTypes[p.Type]:
		return rec, "unsupported record type"
	}
	rec = models.DnsRecord{Type: p.Type, Name: name, Content: p.Content, TTL: p.TTL, Priority: p.Priority}
	if rec.TTL == 0 {
		rec.TTL = 3600
	}
	if err := service.NormalizeDNSRecord(&rec, zone); err != nil {
		return rec, "invalid " + p.Type + " record: " + err.Error()
	}
	return rec, ""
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

// loadDomainForDNS parses domainID, verifies ownership, checks scope. A
// static site must also have a zone.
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
	if !h.requireStaticZone(w, r, domainID) {
		return nil, false
	}

	return domain, true
}

// requireStaticZone answers dns_not_enabled and returns false for a static
// site without a zone: only an owner gives it one. A hosting domain passes,
// as it gets its zone on first use.
func (h *Handler) requireStaticZone(w http.ResponseWriter, r *http.Request, domainID uuid.UUID) bool {
	if mw.AccountKindFromCtx(r.Context()) != models.KindStatic {
		return true
	}
	zone, err := h.dnsZones.FindByDomainID(r.Context(), domainID)
	if err != nil {
		slog.Error("dns zone lookup failed", "domain_id", domainID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
		return false
	}
	if zone == nil {
		httputil.RespondError(w, http.StatusNotFound, "dns_not_enabled")
		return false
	}
	return true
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

// getOrCreateZone returns the domain's zone, creating it when missing, except
// for a static site. On failure it writes the error response and returns false.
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
	if zone == nil {
		httputil.RespondError(w, http.StatusNotFound, "dns_not_enabled")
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
// BIND format
// ---------------------------------------------------------------------------

func exportRecordsToBIND(zoneName string, records []models.DnsRecord) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "; Zone file for %s\n", zoneName)
	sb.WriteString("; Exported by PH Panel\n")
	fmt.Fprintf(&sb, "$ORIGIN %s.\n\n", zoneName)

	for _, r := range records {
		name := r.Name
		if name == "" {
			name = "@"
		} else if strings.EqualFold(name, zoneName) {
			// A bare zone name is accepted as an apex shorthand on import.
			name += "." + zoneName + "."
		}
		fmt.Fprintf(&sb, "%-24s %d IN %-6s %s\n", name, r.TTL, r.Type, service.ZoneFileData(&r))
	}
	return sb.String()
}
