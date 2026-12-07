package alerts_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard/netguardtest"
)

func samplePayload() alerts.Payload {
	now := time.Now().UTC()
	return alerts.Payload{
		AlertID:      uuid.New().String(),
		Rule:         "cert_expiring",
		Severity:     "warn",
		State:        "firing",
		ScopeKey:     "panel",
		Message:      "panel cert expires in 4d",
		FirstFiredAt: now.Add(-time.Hour),
		LastFiredAt:  now,
		Metadata:     map[string]any{"cert_kind": "panel"},
	}
}

func TestWebhookChannel_DeliversAndSignsPayload(t *testing.T) {
	secret := "my-secret"
	var gotSig string
	var gotBody []byte
	var gotUA string
	client, url := webhookTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-PHPanel-Signature")
		gotUA = r.Header.Get("User-Agent")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, url, secret, client)
	res := ch.Deliver(context.Background(), samplePayload())
	require.Equal(t, "sent", res.Status)
	require.NotNil(t, res.HTTPStatus)
	assert.Equal(t, http.StatusOK, *res.HTTPStatus)
	assert.Equal(t, "phpanel-alerts/1.0", gotUA)

	require.True(t, strings.HasPrefix(gotSig, "sha256="), "signature must use sha256= prefix, got %q", gotSig)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(gotBody)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	assert.Equal(t, want, gotSig)

	// Body must be valid JSON containing the payload's alert_id.
	var roundtrip alerts.Payload
	require.NoError(t, json.Unmarshal(gotBody, &roundtrip))
	assert.Equal(t, "cert_expiring", roundtrip.Rule)
}

func TestWebhookChannel_NoSecretSkipsSignature(t *testing.T) {
	var gotSig string
	client, url := webhookTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-PHPanel-Signature")
		w.WriteHeader(http.StatusAccepted)
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, url, "", client)
	res := ch.Deliver(context.Background(), samplePayload())
	assert.Equal(t, "sent", res.Status)
	assert.Empty(t, gotSig, "no secret configured → no signature header")
}

func TestWebhookChannel_RetriesOn5xxThenSucceeds(t *testing.T) {
	var attempts atomic.Int32
	client, url := webhookTestClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	client.Timeout = 2 * time.Second
	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, url, "", client)

	// Use a context with sufficient time for one backoff (1s) + retry.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	res := ch.Deliver(ctx, samplePayload())
	assert.Equal(t, "sent", res.Status, "5xx should be retried; second attempt succeeds")
	assert.Equal(t, int32(2), attempts.Load(), "exactly two attempts expected")
}

func TestWebhookChannel_DoesNotRetry4xx(t *testing.T) {
	var attempts atomic.Int32
	client, url := webhookTestClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, url, "", client)
	res := ch.Deliver(context.Background(), samplePayload())
	assert.Equal(t, "failed", res.Status)
	assert.Equal(t, int32(1), attempts.Load(), "4xx response is terminal — must not retry")
	require.NotNil(t, res.HTTPStatus)
	assert.Equal(t, http.StatusBadRequest, *res.HTTPStatus)
}

func TestBuildPayload_FormatsScopeAndMetadata(t *testing.T) {
	nodeID := uuid.New()
	resolved := time.Now().UTC()
	a := &models.Alert{
		ID: uuid.New(), Rule: "cert_expiring", ScopeKey: "panel",
		NodeID: &nodeID, Severity: "warn", Message: "x",
		Metadata:     []byte(`{"cert_kind":"panel","days":4}`),
		FirstFiredAt: time.Now().UTC().Add(-time.Hour),
		LastFiredAt:  time.Now().UTC(),
		ResolvedAt:   &resolved,
	}
	p, err := alerts.BuildPayload(a, "resolved", "https://panel.example.com")
	require.NoError(t, err)
	assert.Equal(t, "resolved", p.State)
	assert.Equal(t, nodeID.String(), p.NodeID)
	assert.NotNil(t, p.ResolvedAt)
	assert.Equal(t, "panel", p.Metadata["cert_kind"])
	// json.Unmarshal puts numbers as float64; just assert presence.
	_, ok := p.Metadata["days"]
	assert.True(t, ok)
	assert.Equal(t, "https://panel.example.com/fleet/alerts/"+a.ID.String(), p.PanelURL)
}

// Alert channels are configured by the operator, who is inside the trust
// boundary, and the receivers are often on the operator's own network: an
// internal Alertmanager, ntfy, or chat server. The default client therefore
// reaches private addresses, including a receiver on the panel host itself.
func TestWebhookChannel_ReachesAReceiverOnThePanelHost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, srv.URL+"/alert", "", nil)
	res := ch.Deliver(t.Context(), samplePayload())

	assert.Equal(t, "sent", res.Status, res.Error)
	assert.EqualValues(t, 1, hits.Load())
}

func TestWebhookChannel_DeliversToAPrivateNetworkReceiver(t *testing.T) {
	var gotSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-PHPanel-Signature")
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	client := alerts.NewWebhookClient(netguardtest.RoutedAt(map[string]netguardtest.Route{
		"receiver.corp.example.com": {Addr: netip.MustParseAddr("10.0.0.5"), Target: srv.Listener.Addr().String()},
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, "http://receiver.corp.example.com:9093/api/v2/alerts", "s3cret", client)
	res := ch.Deliver(t.Context(), samplePayload())

	assert.Equal(t, "sent", res.Status, res.Error)
	require.NotNil(t, res.HTTPStatus)
	assert.Equal(t, http.StatusAccepted, *res.HTTPStatus)
	assert.True(t, strings.HasPrefix(gotSig, "sha256="), "the private receiver gets the signed request")
}

// Private targets are allowed, but the rest of the policy holds: a redirect
// is not followed and not retried, even to another private address.
func TestWebhookChannel_DoesNotFollowRedirects(t *testing.T) {
	var secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)
	var firstHits atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHits.Add(1)
		http.Redirect(w, r, "http://second.corp.example.com/in", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(first.Close)
	client := alerts.NewWebhookClient(netguardtest.RoutedAt(map[string]netguardtest.Route{
		"receiver.corp.example.com": {Addr: netip.MustParseAddr("10.0.0.5"), Target: first.Listener.Addr().String()},
		"second.corp.example.com":   {Addr: netip.MustParseAddr("10.0.0.6"), Target: second.Listener.Addr().String()},
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, "http://receiver.corp.example.com/in", "", client)
	res := ch.Deliver(t.Context(), samplePayload())

	assert.Zero(t, secondHits.Load(), "the redirect target must never be contacted")
	assert.EqualValues(t, 1, firstHits.Load(), "a redirect is terminal, like a 4xx")
	assert.Equal(t, "failed", res.Status)
	require.NotNil(t, res.HTTPStatus)
	assert.Equal(t, http.StatusTemporaryRedirect, *res.HTTPStatus)
}

// A receiver that fails still does not hand its words back to the operator's
// delivery log; the reason is the fixed category.
func TestWebhookChannel_RecordsAFixedReason(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, "http://"+addr+"/alert", "", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res := ch.Deliver(ctx, samplePayload())

	assert.Equal(t, "failed", res.Status)
	assert.Equal(t, "connection failed", res.Error)
	assert.NotContains(t, res.Error, addr)
}

type webhookRoundTripFunc func(*http.Request) (*http.Response, error)

func (f webhookRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func webhookTestClient(handler http.Handler) (*http.Client, string) {
	return &http.Client{
		Transport: webhookRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}, "http://webhook.test/alert"
}

// A Slack incoming webhook takes {"text": ...} and rejects any other
// body, so a slack-format channel posts a rendered message through the
// same client, signing and retry policy as the generic webhook.
func TestWebhookChannel_SlackFormatPostsText(t *testing.T) {
	var gotBody []byte
	var gotType string
	client, url := webhookTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))

	ch := alerts.NewWebhookChannel(uuid.New(), models.AlertSeverityWarn, url, "", client)
	ch.Format = alerts.WebhookFormatSlack
	p := samplePayload()
	p.Severity = "error"
	p.Rule = "runtime_down"
	p.Message = "tenant runtime down: <php> & co"
	p.PanelURL = "https://panel.example.com/fleet/alerts/" + p.AlertID
	res := ch.Deliver(context.Background(), p)
	require.Equal(t, "sent", res.Status)
	assert.Equal(t, "application/json", gotType)

	var body map[string]string
	require.NoError(t, json.Unmarshal(gotBody, &body))
	require.Len(t, body, 1, "Slack accepts only the text field here: %s", gotBody)
	assert.Equal(t,
		"FIRING error runtime_down: tenant runtime down: &lt;php&gt; &amp; co\n"+p.PanelURL,
		body["text"])

	p.State = "resolved"
	p.PanelURL = ""
	require.Equal(t, "sent", ch.Deliver(context.Background(), p).Status)
	require.NoError(t, json.Unmarshal(gotBody, &body))
	assert.Equal(t, "RESOLVED error runtime_down: tenant runtime down: &lt;php&gt; &amp; co", body["text"])
}

func TestBuildChannel(t *testing.T) {
	channel := func(config string) models.AlertChannel {
		return models.AlertChannel{
			ID: uuid.New(), Kind: models.AlertChannelKindWebhook,
			MinSeverity: models.AlertSeverityWarn, Config: json.RawMessage(config),
		}
	}

	generic, err := alerts.BuildChannel(channel(`{"url":"https://hooks.example.com/x"}`))
	require.NoError(t, err)
	assert.Equal(t, "", generic.(*alerts.WebhookChannel).Format)

	slack, err := alerts.BuildChannel(channel(`{"url":"https://hooks.slack.example.com/x","format":"slack"}`))
	require.NoError(t, err)
	assert.Equal(t, alerts.WebhookFormatSlack, slack.(*alerts.WebhookChannel).Format)

	_, err = alerts.BuildChannel(channel(`{"url":"https://hooks.example.com/x","format":"teams"}`))
	require.Error(t, err)
	_, err = alerts.BuildChannel(channel(`{"format":"slack"}`))
	require.Error(t, err)
}
