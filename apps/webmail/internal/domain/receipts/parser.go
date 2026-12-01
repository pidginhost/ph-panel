// MDN parser. Reads RFC 8098 message/disposition-notification bodies
// and extracts (Original-Message-ID, Final-Recipient, Disposition)
// into a MessageReceipt-ready shape. The parser never trusts the
// outer From header for matching; reporting_from is rendered for
// audit + spoof labeling but plays no role in the match decision.

package receipts

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
)

// ParsedMDN is the parser output. The persistence layer stamps the
// remaining columns (account_id, matched, received_at) on insert.
type ParsedMDN struct {
	OriginatingMessageID string
	ReportingMessageID   string
	ReportingFrom        string
	FinalRecipient       string
	Status               Status
}

// Parse reads an RFC 5322 envelope and returns the embedded
// disposition-notification fields. Returns ErrNotMDN when the body
// is not a multipart/report with report-type=disposition-notification;
// ErrMalformedMDN when the report parts are missing or unreadable.
func Parse(raw []byte) (ParsedMDN, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ParsedMDN{}, fmt.Errorf("%w: %v", ErrMalformedMDN, err)
	}
	contentType := strings.TrimSpace(msg.Header.Get("Content-Type"))
	if contentType == "" {
		return ParsedMDN{}, ErrNotMDN
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		if looksLikeMultipartReport(contentType) {
			return ParsedMDN{}, fmt.Errorf("%w: %v", ErrMalformedMDN, err)
		}
		return ParsedMDN{}, ErrNotMDN
	}
	if !strings.EqualFold(mediaType, "multipart/report") {
		return ParsedMDN{}, ErrNotMDN
	}
	reportType := strings.ToLower(strings.TrimSpace(params["report-type"]))
	if reportType != "disposition-notification" {
		return ParsedMDN{}, ErrNotMDN
	}
	boundary := params["boundary"]
	if boundary == "" {
		return ParsedMDN{}, fmt.Errorf("%w: missing multipart boundary", ErrMalformedMDN)
	}

	out := ParsedMDN{
		ReportingMessageID: normalizeMessageID(msg.Header.Get("Message-Id")),
		ReportingFrom:      strings.TrimSpace(msg.Header.Get("From")),
		Status:             StatusUnknown,
	}

	mr := multipart.NewReader(msg.Body, boundary)
	foundDispositionPart := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ParsedMDN{}, fmt.Errorf("%w: %v", ErrMalformedMDN, err)
		}
		partCT := part.Header.Get("Content-Type")
		partMedia, _, mtErr := mime.ParseMediaType(partCT)
		if mtErr != nil {
			_ = part.Close()
			continue
		}
		if !strings.EqualFold(partMedia, "message/disposition-notification") {
			_ = part.Close()
			continue
		}
		foundDispositionPart = true
		body, readErr := io.ReadAll(part)
		_ = part.Close()
		if readErr != nil {
			return ParsedMDN{}, fmt.Errorf("%w: read DN part: %v", ErrMalformedMDN, readErr)
		}
		if err := applyDispositionFields(&out, body); err != nil {
			return ParsedMDN{}, err
		}
		break
	}
	if !foundDispositionPart {
		return ParsedMDN{}, fmt.Errorf("%w: missing message/disposition-notification part", ErrMalformedMDN)
	}
	if strings.TrimSpace(out.OriginatingMessageID) == "" {
		return ParsedMDN{}, ErrMissingOriginatingID
	}
	return out, nil
}

// applyDispositionFields parses the RFC 8098 message/disposition-
// notification body (a sequence of name: value lines) and writes the
// fields the matcher cares about onto out.
func applyDispositionFields(out *ParsedMDN, body []byte) error {
	// The DN body is line-oriented; folded continuation lines start
	// with whitespace. Reuse net/textproto.MIMEHeader by wrapping it
	// in a faux mail.ReadMessage with a trailing CRLF if missing.
	body = bytes.TrimSpace(body)
	if !bytes.HasSuffix(body, []byte("\n\n")) && !bytes.HasSuffix(body, []byte("\r\n\r\n")) {
		body = append(body, []byte("\r\n\r\n")...)
	}
	dn, err := mail.ReadMessage(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: parse DN body: %v", ErrMalformedMDN, err)
	}
	out.OriginatingMessageID = normalizeMessageID(dn.Header.Get("Original-Message-Id"))
	out.FinalRecipient = stripRecipientType(dn.Header.Get("Final-Recipient"))
	if s := classifyDisposition(dn.Header.Get("Disposition")); s != "" {
		out.Status = s
	}
	return nil
}

// normalizeMessageID strips the angle-bracket wrapper RFC 5322
// Message-ID values use so persisted ids match the rest of webmail.
func normalizeMessageID(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>' {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// stripRecipientType strips the "rfc822;" prefix RFC 8098 mandates
// on Final-Recipient. Returns the lowercased mailbox address.
func stripRecipientType(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, ';'); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// classifyDisposition maps the RFC 8098 Disposition header to one
// of our fixed Status values.
func classifyDisposition(raw string) Status {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	// Examples: "manual-action/MDN-sent-manually; displayed"
	//           "automatic-action/MDN-sent-automatically; deleted"
	parts := strings.SplitN(raw, ";", 2)
	if len(parts) < 2 {
		return StatusUnknown
	}
	keyword := strings.TrimSpace(parts[1])
	if idx := strings.IndexByte(keyword, '/'); idx >= 0 {
		keyword = strings.TrimSpace(keyword[:idx])
	}
	switch keyword {
	case "displayed":
		return StatusDisplayed
	case "deleted":
		return StatusDeleted
	case "dispatched":
		return StatusDispatched
	case "processed":
		return StatusProcessed
	case "failed":
		return StatusFailed
	case "denied":
		return StatusDenied
	default:
		return StatusUnknown
	}
}

func looksLikeMultipartReport(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	return contentType == "multipart/report" || strings.HasPrefix(contentType, "multipart/report;")
}
