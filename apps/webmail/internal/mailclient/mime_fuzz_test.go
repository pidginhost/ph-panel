package mailclient

import (
	"strconv"
	"testing"
)

// FuzzParseDisplayParts drives the inbound-message MIME parser with
// adversarial raw bytes. parseDisplayParts reads untrusted mail fetched
// from IMAP, so the security-critical properties are that it never
// panics and never returns structurally impossible output. The fuzzer
// asserts:
//
//   - the parser never panics on arbitrary input;
//   - on success, every attachment carries a positive 1-based part
//     index and a non-negative size;
//   - on success, no recorded reference token is empty.
func FuzzParseDisplayParts(f *testing.F) {
	f.Add([]byte("From: a@x\r\nTo: b@y\r\nSubject: hi\r\n\r\nplain body\r\n"))
	f.Add([]byte("Content-Type: text/html\r\n\r\n<p>hi</p>"))
	f.Add([]byte("References: <a@x> <b@y>\r\nContent-Type: text/plain\r\n\r\nbody"))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: text/plain\r\n\r\nhello\r\n" +
		"--B\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"f.pdf\"\r\n\r\nPDFDATA\r\n" +
		"--B--\r\n"))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\ntruncated"))
	f.Add([]byte("Content-Type: multipart/alternative; boundary=\"\"\r\n\r\n----\r\n"))
	f.Add([]byte(""))
	f.Add([]byte("\r\n\r\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		parts, err := parseDisplayParts(raw)
		if err != nil {
			return
		}
		for _, att := range parts.Attachments {
			n, convErr := strconv.Atoi(att.PartPath)
			if convErr != nil || n < 1 {
				t.Fatalf("attachment part path %q is not a positive index", att.PartPath)
			}
			if att.Size < 0 {
				t.Fatalf("attachment %q has negative size %d", att.Filename, att.Size)
			}
		}
		for _, ref := range parts.References {
			if ref == "" {
				t.Fatal("parsed an empty reference token")
			}
		}
	})
}
