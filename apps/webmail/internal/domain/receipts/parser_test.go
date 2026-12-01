package receipts

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseNormalizesIDsPreservesReportingFromAndClassifiesModifier(t *testing.T) {
	raw := []byte("From: Read Receipt <Receipts@Example.COM>\r\n" +
		"Message-ID: <report-1@example.com>\r\n" +
		"Content-Type: multipart/report; report-type=disposition-notification; boundary=\"receipt-boundary\"\r\n" +
		"\r\n" +
		"--receipt-boundary\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"The message was displayed.\r\n" +
		"--receipt-boundary\r\n" +
		"Content-Type: message/disposition-notification\r\n" +
		"\r\n" +
		"Reporting-UA: example.test\r\n" +
		"Final-Recipient: rfc822; Alice@Example.COM\r\n" +
		"Original-Message-ID: <orig-1@example.com>\r\n" +
		"Disposition: manual-action/MDN-sent-manually; displayed/error\r\n" +
		"\r\n" +
		"--receipt-boundary--\r\n")

	got, err := Parse(raw)
	require.NoError(t, err)
	require.Equal(t, "orig-1@example.com", got.OriginatingMessageID)
	require.Equal(t, "report-1@example.com", got.ReportingMessageID)
	require.Equal(t, "Read Receipt <Receipts@Example.COM>", got.ReportingFrom)
	require.Equal(t, "alice@example.com", got.FinalRecipient)
	require.Equal(t, StatusDisplayed, got.Status)
}

func TestParseClassifiesNonMDNAndMalformedReport(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want error
	}{
		{
			name: "ordinary message without content type",
			raw:  []byte("From: Sender <sender@example.com>\r\nSubject: Hello\r\n\r\nBody\r\n"),
			want: ErrNotMDN,
		},
		{
			name: "ordinary text message",
			raw: []byte("From: Sender <sender@example.com>\r\n" +
				"Content-Type: text/plain; charset=utf-8\r\n\r\nBody\r\n"),
			want: ErrNotMDN,
		},
		{
			name: "report with different report type",
			raw: []byte("From: Mailer <mailer@example.com>\r\n" +
				"Content-Type: multipart/report; report-type=delivery-status; boundary=\"b\"\r\n" +
				"\r\n--b--\r\n"),
			want: ErrNotMDN,
		},
		{
			name: "mdn report missing machine readable part",
			raw: []byte("From: Read Receipt <receipt@example.com>\r\n" +
				"Content-Type: multipart/report; report-type=disposition-notification; boundary=\"b\"\r\n" +
				"\r\n" +
				"--b\r\nContent-Type: text/plain\r\n\r\nDisplayed\r\n" +
				"--b--\r\n"),
			want: ErrMalformedMDN,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.raw)
			require.Error(t, err)
			require.Truef(t, errors.Is(err, tt.want), "got %v, want %v", err, tt.want)
		})
	}
}
