package admin_test

import (
	"encoding/json"
	"testing"
)

// decodeData unwraps the {"data": ...} envelope every admin handler emits
// via httputil.RespondJSON / RespondList and decodes the inner value into
// dst. Tests that assert on response bodies must go through this rather
// than unmarshalling the raw body, which carries the envelope.
func decodeData(t *testing.T, body []byte, dst any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode response envelope: %v (body: %s)", err, body)
	}
	if err := json.Unmarshal(env.Data, dst); err != nil {
		t.Fatalf("decode response data: %v (data: %s)", err, env.Data)
	}
}
