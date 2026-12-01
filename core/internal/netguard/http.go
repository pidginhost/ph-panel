package netguard

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"
)

// Failure reasons are the only text about a failed request that may be shown
// to the person who supplied the URL. The raw error names the resolved
// address and the port's state, and for a target that does not speak HTTP it
// quotes whatever the target sent back; stored where a tenant can read it,
// that turns a webhook into a port scanner and a banner grabber.
const (
	ReasonBlocked    = "blocked address"
	ReasonPort       = "port not allowed"
	ReasonTimeout    = "timeout"
	ReasonTLS        = "tls handshake failed"
	ReasonConnection = "connection failed"
)

// HTTPClient opens a vetted connection for every request, including retries.
// Connection reuse and HTTP/2 multiplexing would skip the next DNS check.
//
// It never consults an environment proxy, which would resolve and connect to
// the target itself, out of the guard's reach. It never follows a redirect:
// the redirect response is returned as it is, so the caller records a 3xx.
// Following one would send the signed body to a host the URL's owner never
// registered, and that second hop is where a public receiver would bounce
// the panel to an internal address.
//
// With ports, it connects only to those destination ports and refuses any
// other with ErrBlockedPort, on every connection.
func (g *Guard) HTTPClient(timeout time.Duration, allowPrivate bool, ports ...uint16) *http.Client {
	dial := g.dialContext(allowPrivate, ports)
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				// Transport detaches dial contexts from request cancellation.
				// Bound DNS and TCP together so a timed-out attempt cannot
				// leave resolution or connection work running indefinitely.
				if timeout > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, timeout)
					defer cancel()
				}
				return dial(ctx, network, addr)
			},
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    10 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// FailureReason maps an error from a request made with HTTPClient to one of
// the fixed reasons above.
func FailureReason(err error) string {
	switch {
	case errors.Is(err, ErrBlockedAddress):
		return ReasonBlocked
	case errors.Is(err, ErrBlockedPort):
		return ReasonPort
	case isTimeout(err):
		return ReasonTimeout
	case isTLSFailure(err):
		return ReasonTLS
	default:
		return ReasonConnection
	}
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// isTLSFailure covers a certificate that does not verify and a target that
// does not speak TLS at all. net/http reports the second case as
// ErrSchemeMismatch when the target answered in plain HTTP, and as a TLS
// record error otherwise.
func isTLSFailure(err error) bool {
	var verifyErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	return errors.As(err, &verifyErr) || errors.As(err, &recordErr) || errors.Is(err, http.ErrSchemeMismatch)
}
