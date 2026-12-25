package service

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// maxDNSTTL is the longest TTL RFC 2181 section 8 allows.
const maxDNSTTL = math.MaxInt32

// DNSRecordError says which part of a record the nameserver would refuse.
type DNSRecordError struct {
	Code   string
	Detail string
}

func (e *DNSRecordError) Error() string { return e.Detail }

// DNSOwnerName maps the labels of a record owner to the form DNS uses. Owner
// labels may contain underscores or wildcards, so each label is mapped on its
// own, without hosted-domain syntax for the whole name. IDNA separators are
// split first, so that service labels do not prevent the mapping and the root
// label still tells absolute from relative owners.
func DNSOwnerName(name string) string {
	name = strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(name)
	return strings.Join(domainname.LookupNames(strings.Split(strings.TrimSpace(name), ".")), ".")
}

// NormalizeDNSRecord checks a new record as a whole and brings its name and
// content into the form the panel stores.
func NormalizeDNSRecord(rec *models.DnsRecord, zone string) error {
	if err := NormalizeDNSRecordName(rec, zone); err != nil {
		return err
	}
	if err := ValidateDNSRecordTTL(rec.TTL); err != nil {
		return err
	}
	return ValidateDNSRecordData(rec, zone)
}

// NormalizeDNSRecordName makes rec's owner relative to zone, "@" for the zone
// itself. A name that ends in the zone's name is taken as a full name, with or
// without the final dot. It refuses an owner outside the zone and one the
// node's nameserver cannot read: a single refused record fails the sync of the
// whole zone.
func NormalizeDNSRecordName(rec *models.DnsRecord, zone string) error {
	name := DNSOwnerName(rec.Name)
	zone = strings.TrimSuffix(DNSOwnerName(zone), ".")
	full := strings.TrimSuffix(name, ".")
	switch {
	case name == "@" || name == "" || full == zone:
		rec.Name = "@"
		return nil
	case strings.HasSuffix(full, "."+zone):
		name = strings.TrimSuffix(full, "."+zone)
	case full != name:
		return &DNSRecordError{"invalid_record_name", fmt.Sprintf("%s is outside the zone %s", name, zone)}
	}
	// "@.example.com" is no name for the zone either: callers refuse apex
	// records by the name they were given.
	if err := checkDNSName(name + "." + zone + "."); err != nil {
		return &DNSRecordError{"invalid_record_name", err.Error()}
	}
	rec.Name = name
	return nil
}

// ValidateDNSRecordData checks rec's type, content and priority the way the
// node's nameserver reads them, and trims the content of blanks around it. The
// checks were compared with knotc zone-set of Knot 3.4.
func ValidateDNSRecordData(rec *models.DnsRecord, zone string) error {
	err := validateDNSRecordData(rec, zone)
	if err != nil {
		return &DNSRecordError{"invalid_record_content", err.Error()}
	}
	if rec.Type == "CNAME" && rec.Name == "@" {
		return &DNSRecordError{"invalid_record_name", "the domain itself cannot be a CNAME; use A and AAAA records"}
	}
	if rec.Type != "TXT" {
		rec.Content = strings.TrimSpace(rec.Content)
	}
	return nil
}

func validateDNSRecordData(rec *models.DnsRecord, zone string) error {
	switch rec.Type {
	case "CAA":
		return ValidateCAA(rec.Content)
	case "TXT":
		_, err := CanonicalTXT(rec.Content)
		return err
	}
	if strings.ContainsAny(rec.Content, "\r\n") {
		return errors.New("line break in record data")
	}
	fields := strings.Fields(dnsRecordData(rec))
	numbers := 0
	form := "one host name"
	switch rec.Type {
	case "A", "AAAA":
		form = "one IPv4 address"
		if rec.Type == "AAAA" {
			form = "one IPv6 address"
		}
		if len(fields) == 1 {
			ip, err := netip.ParseAddr(fields[0])
			if err == nil && ip.Zone() == "" && ip.Is4() == (rec.Type == "A") {
				return nil
			}
		}
		return fmt.Errorf("the value must be %s", form)
	case "MX":
		numbers, form = 1, "a priority from 0 to 65535 and one host name"
	case "SRV":
		numbers, form = 3, "a priority, a weight and a port, each from 0 to 65535, and one host name"
	}
	if !isCompleteDNSData(fields, numbers) {
		return fmt.Errorf("the value must be %s", form)
	}
	target := fields[numbers]
	switch {
	case target == "@" || target == ".":
		return nil
	case !strings.HasSuffix(target, "."):
		target += "." + strings.TrimSuffix(zone, ".") + "."
	}
	return checkDNSName(target)
}

// ValidateDNSRecordTTL refuses a TTL that DNS cannot carry.
func ValidateDNSRecordTTL(ttl int) error {
	if ttl < 0 || ttl > maxDNSTTL {
		return &DNSRecordError{"invalid_record_ttl", fmt.Sprintf("the TTL must be from 0 to %d seconds", maxDNSTTL)}
	}
	return nil
}

// checkDNSName reports why the node's nameserver would not read name, an
// absolute name in zone file form.
func checkDNSName(name string) error {
	const maxLabel, maxWire = 63, 255
	label, wire := 0, 1
	for i := 0; i < len(name); i++ {
		ch := name[i]
		switch {
		case ch == '.':
			if label == 0 {
				return fmt.Errorf("%s has an empty part between two dots", name)
			}
			wire += label + 1
			label = 0
			continue
		case ch == '\\':
			_, n, err := readDNSEscape(name[i+1:])
			if err != nil {
				return err
			}
			i += n
		case !isASCIIAlnum(ch) && !strings.ContainsRune("-_*/", rune(ch)):
			return fmt.Errorf("%s contains %q; names use letters, digits, - and _", name, ch)
		}
		if label++; label > maxLabel {
			return fmt.Errorf("a part of %s is longer than %d characters", name, maxLabel)
		}
	}
	if wire > maxWire {
		return fmt.Errorf("the full name is longer than DNS allows: %s", name)
	}
	return nil
}

// dnsRecordData is the data the node gets for rec. MX and SRV rows keep their
// first field in Priority; a row with priority zero may hold it in the content
// instead.
func dnsRecordData(rec *models.DnsRecord) string {
	numbers := map[string]int{"MX": 1, "SRV": 3}[rec.Type]
	if numbers == 0 {
		return rec.Content
	}
	content := strings.TrimSpace(rec.Content)
	if rec.Priority == 0 && isCompleteDNSData(strings.Fields(content), numbers) {
		return content
	}
	return fmt.Sprintf("%d %s", rec.Priority, content)
}

// isCompleteDNSData reports whether fields are as many 16-bit numbers and one
// more field.
func isCompleteDNSData(fields []string, numbers int) bool {
	if len(fields) != numbers+1 {
		return false
	}
	for _, n := range fields[:numbers] {
		if _, err := strconv.ParseUint(n, 10, 16); err != nil {
			return false
		}
	}
	return true
}

// ZoneFileData is rec's data as a zone file line carries it.
func ZoneFileData(rec *models.DnsRecord) string {
	data := dnsRecordData(rec)
	if rec.Type == "TXT" {
		if canonical, err := CanonicalTXT(data); err == nil {
			return canonical
		}
	}
	return data
}

// CanonicalTXT reads TXT data the way the agent does and returns it as quoted
// strings of at most 255 bytes. Data that starts with a quote is zone file
// text: strings, quoted or bare, separated by blanks. Any other data is the
// text itself. It mirrors canonicalTXT in the agent
// (internal/provisioner/dns/knot/txt.go); keep the two in step.
func CanonicalTXT(data string) (string, error) {
	var b strings.Builder
	s := strings.TrimLeft(data, " \t")
	if !strings.HasPrefix(s, `"`) {
		err := writeTXTString(&b, []byte(data))
		return b.String(), err
	}
	if strings.ContainsAny(data, "\r\n") {
		return "", errors.New("line break in record data")
	}
	for s != "" {
		var value []byte
		var err error
		if s[0] == '"' {
			value, s, err = readDNSQuoted(s[1:])
			if err == nil && s != "" && s[0] != ' ' && s[0] != '\t' {
				err = errors.New("text right after a closing quote; separate strings with a space")
			}
		} else {
			value, s, err = readDNSBare(s)
		}
		if err != nil {
			return "", err
		}
		if err := writeTXTString(&b, value); err != nil {
			return "", err
		}
		s = strings.TrimLeft(s, " \t")
	}
	return b.String(), nil
}

func writeTXTString(b *strings.Builder, value []byte) error {
	const maxString = 255
	for {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		n := min(len(value), maxString)
		b.WriteByte('"')
		for _, ch := range value[:n] {
			switch {
			case ch == '"' || ch == '\\':
				b.WriteByte('\\')
				b.WriteByte(ch)
			case ch >= 0x20 && ch < 0x7f:
				b.WriteByte(ch)
			default:
				fmt.Fprintf(b, `\%03d`, ch)
			}
		}
		b.WriteByte('"')
		if b.Len() > math.MaxUint16 {
			return errors.New("the text is longer than a TXT record can hold")
		}
		if value = value[n:]; len(value) == 0 {
			return nil
		}
	}
}
