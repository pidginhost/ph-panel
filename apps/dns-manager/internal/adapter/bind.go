package adapter

import (
	"fmt"
	"strconv"
	"strings"
)

// ExportRecordsToBIND converts a slice of records into BIND zone file format.
func ExportRecordsToBIND(zoneName string, records []Record) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "; Zone file for %s\n", zoneName)
	sb.WriteString("; Exported by PH Panel DNS Manager\n")
	fmt.Fprintf(&sb, "$ORIGIN %s.\n\n", zoneName)

	for _, r := range records {
		name := r.Name
		if name == "" || name == "@" {
			name = "@"
		}

		switch r.Type {
		case "MX":
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %d %s\n", name, r.TTL, r.Type, r.Priority, r.Content)
		case "SRV":
			// SRV content is expected as "weight port target"
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %d %s\n", name, r.TTL, r.Type, r.Priority, r.Content)
		case "CAA":
			fmt.Fprintf(&sb, "%-24s %d IN %-6s %s\n", name, r.TTL, r.Type, r.Content)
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

// ParseBINDRecords parses BIND zone file lines into RecordInput slices.
// Skips directives ($ORIGIN, $TTL), comments, and blank lines.
func ParseBINDRecords(bindData string) ([]RecordInput, error) {
	var records []RecordInput
	lines := strings.Split(bindData, "\n")

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "$") {
			continue
		}

		rec, err := parseBINDLine(line)
		if err != nil {
			continue // skip unparseable lines
		}
		if err := ValidateRecordInput(rec); err != nil {
			return nil, fmt.Errorf("invalid record %q: %w", line, err)
		}
		records = append(records, rec)
	}

	return records, nil
}

// parseBINDLine parses a single BIND record line.
// Expected formats:
//
//	name TTL IN TYPE content
//	name IN TYPE content
//	name TYPE content
func parseBINDLine(line string) (RecordInput, error) {
	// Strip inline comments
	if idx := strings.Index(line, " ;"); idx >= 0 {
		line = line[:idx]
	}

	fields := strings.Fields(line)
	if len(fields) < 3 {
		return RecordInput{}, fmt.Errorf("too few fields: %q", line)
	}

	var (
		name    string
		ttl     int
		recType string
		content string
		idx     int
	)

	name = fields[0]
	idx = 1

	// Check if next field is TTL (numeric)
	if idx < len(fields) {
		if v, err := strconv.Atoi(fields[idx]); err == nil {
			ttl = v
			idx++
		}
	}

	// Skip "IN" class
	if idx < len(fields) && strings.EqualFold(fields[idx], "IN") {
		idx++
	}

	if idx >= len(fields) {
		return RecordInput{}, fmt.Errorf("no record type found: %q", line)
	}

	recType = strings.ToUpper(fields[idx])
	idx++

	if idx >= len(fields) {
		return RecordInput{}, fmt.Errorf("no content found: %q", line)
	}

	var priority int
	if recType == "MX" || recType == "SRV" {
		if v, err := strconv.Atoi(fields[idx]); err == nil {
			priority = v
			idx++
		}
	}

	content = strings.Join(fields[idx:], " ")
	// Remove surrounding quotes from TXT records
	if recType == "TXT" {
		content = strings.Trim(content, "\"")
	}
	// Remove trailing dots from hostnames
	content = strings.TrimSuffix(content, ".")

	if ttl == 0 {
		ttl = 3600 // default
	}

	return RecordInput{
		Type:     recType,
		Name:     name,
		Content:  content,
		TTL:      ttl,
		Priority: priority,
	}, nil
}
