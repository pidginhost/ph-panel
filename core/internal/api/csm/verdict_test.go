package csm

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testNonce = "9a7e84f0c123ab45e102d4f8b9c1d3e0"

// csmVerdictReply is CSM's verdict.Response.
type csmVerdictReply struct {
	Verdict   string `json:"verdict,omitempty"`
	TenantID  string `json:"tenant_id,omitempty"`
	Note      string `json:"note,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// csmAcceptsVerdictReply runs the checks CSM's verdict client (Client.Ask in
// CSM's internal/verdict/client.go) applies to a reply with a secret
// configured and response signing required, which is CSM's default. Any
// error means CSM discards the reply and blocks.
func csmAcceptsVerdictReply(secret, nonce string, rec *httptest.ResponseRecorder) (csmVerdictReply, error) {
	if rec.Code != http.StatusOK {
		return csmVerdictReply{}, fmt.Errorf("verdict callback HTTP %d", rec.Code)
	}
	data := rec.Body.Bytes()
	if len(data) > 64<<10 {
		return csmVerdictReply{}, fmt.Errorf("response exceeds 64 KB")
	}
	header := rec.Header().Get("X-CSM-Signature")
	if header == "" {
		return csmVerdictReply{}, fmt.Errorf("missing signature header")
	}
	if !strings.HasPrefix(header, "sha256=") {
		return csmVerdictReply{}, fmt.Errorf("unsupported algorithm")
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return csmVerdictReply{}, fmt.Errorf("signature is not valid hex")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return csmVerdictReply{}, fmt.Errorf("signature mismatch")
	}
	var out csmVerdictReply
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&out); err != nil {
		return csmVerdictReply{}, fmt.Errorf("decode: %w", err)
	}
	var trailing struct{}
	if err := dec.Decode(&trailing); err != io.EOF {
		return csmVerdictReply{}, fmt.Errorf("trailing JSON")
	}
	if out.Verdict != "" && out.Verdict != "block" && out.Verdict != "allow" {
		return csmVerdictReply{}, fmt.Errorf("unknown verdict %q", out.Verdict)
	}
	if out.Nonce == "" {
		return csmVerdictReply{}, fmt.Errorf("missing nonce")
	}
	if subtle.ConstantTimeCompare([]byte(out.Nonce), []byte(nonce)) != 1 {
		return csmVerdictReply{}, fmt.Errorf("nonce mismatch")
	}
	if out.Timestamp == 0 {
		return csmVerdictReply{}, fmt.Errorf("missing timestamp")
	}
	drift := time.Since(time.Unix(out.Timestamp, 0))
	if drift < 0 {
		drift = -drift
	}
	if drift > 5*time.Minute {
		return csmVerdictReply{}, fmt.Errorf("timestamp drift %s", drift)
	}
	return out, nil
}

func verdictBody(ip, nonce string, ts int64) []byte {
	body, _ := json.Marshal(map[string]any{
		"ip": ip, "reason": "mail_bruteforce", "severity": "auto", "source": "auto_response",
		"nonce": nonce, "timestamp": ts,
	})
	return body
}

func postVerdict(t *testing.T, router http.Handler, nodeID uuid.UUID, secret string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/verdict", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSM-Signature", sign(body, secret))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestHandleVerdict_BlocksWithAReplyCSMAccepts(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)

	rec := postVerdict(t, router, nodeID, store.secrets.VerdictHMAC, verdictBody("203.0.113.20", testNonce, time.Now().Unix()))

	reply, err := csmAcceptsVerdictReply(store.secrets.VerdictHMAC, testNonce, rec)
	require.NoError(t, err, rec.Body.String())
	assert.Equal(t, "block", reply.Verdict)
	assert.Empty(t, reply.TenantID, "an address maps to no tenant, so none is invented")
	require.Len(t, store.verdicts, 1)
	v := store.verdicts[0]
	assert.Equal(t, "203.0.113.20", v.IP)
	assert.Equal(t, "block", v.Verdict)
	assert.Equal(t, testNonce, v.Nonce)
	assert.Equal(t, "mail_bruteforce", v.Reason)

	// CSM rejects a reply signed with any other key.
	_, err = csmAcceptsVerdictReply("other-secret", testNonce, rec)
	require.Error(t, err)
}

// CSM must never block another node of the fleet: the panel answers allow
// for any enrolled node's address, IPv4-mapped spelling included.
func TestHandleVerdict_AllowsAFleetNodeAddress(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	store.fleetNodes = map[netip.Addr]string{netip.MustParseAddr("198.51.100.7"): "node-7"}
	router := testRouter(store)

	rec := postVerdict(t, router, nodeID, store.secrets.VerdictHMAC, verdictBody("::ffff:198.51.100.7", testNonce, time.Now().Unix()))

	reply, err := csmAcceptsVerdictReply(store.secrets.VerdictHMAC, testNonce, rec)
	require.NoError(t, err, rec.Body.String())
	assert.Equal(t, "allow", reply.Verdict)
	assert.Contains(t, reply.Note, "node-7")
	require.Len(t, store.verdicts, 1)
	assert.Equal(t, "allow", store.verdicts[0].Verdict)
	assert.Equal(t, reply.Note, store.verdicts[0].Note)
	assert.Equal(t, "198.51.100.7", store.verdicts[0].IP)
}

// Every refusal is a 4xx: CSM treats any non-200 as no decision and blocks,
// which is the safe outcome for a request the panel cannot trust.
func TestHandleVerdict_RefusesUntrustedRequests(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name   string
		body   []byte
		secret string
		code   int
	}{
		{"bad signature", verdictBody("203.0.113.20", testNonce, now.Unix()), "wrong-secret", http.StatusUnauthorized},
		{"no nonce", verdictBody("203.0.113.20", "", now.Unix()), "", http.StatusBadRequest},
		{"malformed nonce", verdictBody("203.0.113.20", "not-hex-"+testNonce, now.Unix()), "", http.StatusBadRequest},
		{"no timestamp", verdictBody("203.0.113.20", testNonce, 0), "", http.StatusBadRequest},
		{"stale", verdictBody("203.0.113.20", testNonce, now.Add(-6*time.Minute).Unix()), "", http.StatusBadRequest},
		{"from the future", verdictBody("203.0.113.20", testNonce, now.Add(6*time.Minute).Unix()), "", http.StatusBadRequest},
		{"bad address", verdictBody("not-an-ip", testNonce, now.Unix()), "", http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			nodeID := uuid.New()
			store := newFakeStore(nodeID)
			secret := c.secret
			if secret == "" {
				secret = store.secrets.VerdictHMAC
			}
			rec := postVerdict(t, testRouter(store), nodeID, secret, c.body)
			assert.Equal(t, c.code, rec.Code, rec.Body.String())
			assert.Empty(t, store.verdicts)
		})
	}
}

// A captured request replayed inside the timestamp window carries a nonce
// the panel already answered for that node.
func TestHandleVerdict_RefusesAReplayedNonce(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	body := verdictBody("203.0.113.20", testNonce, time.Now().Unix())

	first := postVerdict(t, router, nodeID, store.secrets.VerdictHMAC, body)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	replay := postVerdict(t, router, nodeID, store.secrets.VerdictHMAC, body)

	assert.Equal(t, http.StatusConflict, replay.Code, replay.Body.String())
	assert.Len(t, store.verdicts, 1)
	_, err := csmAcceptsVerdictReply(store.secrets.VerdictHMAC, testNonce, replay)
	assert.Error(t, err, "CSM falls back to blocking")
}
