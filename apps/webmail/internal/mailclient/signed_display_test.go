package mailclient

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckSignedDisplayRejectsVisibleUnsignedParts(t *testing.T) {
	entity := "Content-Type: text/plain\r\n\r\nsigned text"
	signature := "Content-Type: application/pkcs7-signature\r\n\r\nsignature"
	wrap := func(boundary, first, second string) string {
		return "Content-Type: multipart/signed; boundary=\"" + boundary + "\"\r\n\r\n--" + boundary + "\r\n" + first + "\r\n--" + boundary + "\r\n" + second + "\r\n--" + boundary + "--\r\n"
	}
	encoded := wrap("=?utf-8?q?view?=", entity, signature)
	encoded = strings.Replace(encoded, "\r\n\r\n", "\r\n\r\n--view\r\nContent-Type: text/html\r\n\r\nunsigned text\r\n--view--\r\n", 1)
	cases := []struct {
		name       string
		raw        string
		attachment bool
	}{
		{"encoded boundary", encoded, false},
		{"spaced header", "Content-Type : text/html\r\n" + wrap("b", entity, signature), false},
		{"HTML signature", wrap("b", entity, "Content-Type: text/html\r\n\r\nunsigned text"), false},
		{"multipart signature", wrap("b", entity, "Content-Type: multipart/mixed; boundary=inner\r\n\r\n--inner\r\nContent-Type: text/html\r\n\r\nunsigned text\r\n--inner--\r\n"), false},
		{"attachment signature", wrap("b", entity, "Content-Type: text/plain\r\nContent-Disposition: attachment; filename=unsigned.txt\r\n\r\nunsigned text"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := parseDisplayParts([]byte(tc.raw))
			require.NoError(t, err, "the view must successfully parse the unsigned content")
			if tc.attachment {
				require.Len(t, parts.Attachments, 1)
				require.Equal(t, "unsigned.txt", parts.Attachments[0].Filename)
			} else if tc.name == "spaced header" {
				require.Contains(t, parts.HTML, "application/pkcs7-signature", "the view exposes the whole unsigned wrapper")
			} else {
				require.Contains(t, parts.HTML, "unsigned text")
			}
			require.Error(t, CheckSignedDisplay([]byte(tc.raw), []byte(entity)))
		})
	}
}

func TestCheckSignedDisplayPreservesSignedMultipartContent(t *testing.T) {
	entity := "Content-Type: multipart/mixed; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/html\r\n\r\n<p>signed HTML</p>\r\n" +
		"--inner\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Disposition: attachment; filename=signed.txt\r\n\r\ncaf\xe9\r\n--inner--\r\n"
	raw := "Content-Type: multipart/signed; boundary=outer\r\n\r\n" +
		"--outer\r\n" + entity + "\r\n--outer\r\nContent-Type: application/pkcs7-signature\r\n\r\nsignature\r\n--outer--\r\n"
	parts, err := parseDisplayParts([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, "<p>signed HTML</p>", parts.HTML)
	require.Len(t, parts.Attachments, 1)
	require.Equal(t, "signed.txt", parts.Attachments[0].Filename)
	require.NoError(t, CheckSignedDisplay([]byte(raw), []byte(entity)))

	for _, tc := range []struct {
		name string
		old  string
		new  string
	}{
		{"body changed", "signed HTML", "unsigned HTML"},
		{"header changed", "filename=signed.txt", "filename=unsigned.txt"},
		{"extra part", "--outer--", "--outer\r\nContent-Type: text/plain\r\n\r\nunsigned\r\n--outer--"},
		{"raw fallback", "Content-Type: application/pkcs7-signature", "Content-Transfer-Encoding: base64\r\nContent-Type: application/pkcs7-signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := strings.Replace(raw, tc.old, tc.new, 1)
			require.NotEqual(t, raw, modified)
			if tc.name == "raw fallback" {
				_, err := parseDisplayParts([]byte(modified))
				require.Error(t, err, "invalid signature encoding must trigger the view's raw fallback")
			}
			require.Error(t, CheckSignedDisplay([]byte(modified), []byte(entity)))
		})
	}
}
