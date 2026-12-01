package http

import (
	"encoding/json"
	"strings"
	"testing"
)

func mkResp(t *testing.T, name, callID, argsJSON string) MethodResponse {
	t.Helper()
	return MethodResponse{name, json.RawMessage(argsJSON), callID}
}

func TestResolveBackRef_TopLevel(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a","b"]}`),
	}
	got, err := ResolveBackRef(prev, "#0/ids")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	if err := json.Unmarshal(got, &ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("ids=%v", ids)
	}
}

func TestResolveBackRef_WholeBody(t *testing.T) {
	// "#0" with no path must return the whole args blob.
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"k":1}`),
	}
	got, err := ResolveBackRef(prev, "#0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != `{"k":1}` {
		t.Fatalf("whole body: %s", got)
	}
}

func TestResolveBackRef_NestedListIndex(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"list":[{"id":"x"},{"id":"y"}]}`),
	}
	got, err := ResolveBackRef(prev, "#0/list/1/id")
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := json.Unmarshal(got, &id); err != nil {
		t.Fatal(err)
	}
	if id != "y" {
		t.Fatalf("id=%q", id)
	}
}

func TestResolveBackRef_DeepObjectField(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Mailbox/get", "0", `{"a":{"b":{"c":{"d":"deep"}}}}`),
	}
	got, err := ResolveBackRef(prev, "#0/a/b/c/d")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Trim(string(got), `"`) != "deep" {
		t.Fatalf("deep: %s", got)
	}
}

func TestResolveBackRef_NotAReference(t *testing.T) {
	if _, err := ResolveBackRef(nil, "not-a-ref"); err == nil {
		t.Fatal("expected error for non-# string")
	}
}

func TestResolveBackRef_EmptyHash(t *testing.T) {
	if _, err := ResolveBackRef(nil, "#"); err == nil {
		t.Fatal("expected error for bare '#'")
	}
}

func TestResolveBackRef_IndexOutOfRange(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	if _, err := ResolveBackRef(prev, "#5/ids"); err == nil {
		t.Fatal("expected out-of-range error")
	}
}

func TestResolveBackRef_NegativeIndex(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	// "#-1" parses as int(-1); must be rejected.
	if _, err := ResolveBackRef(prev, "#-1/ids"); err == nil {
		t.Fatal("expected negative-index error")
	}
}

func TestResolveBackRef_NonIntegerIndex(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	if _, err := ResolveBackRef(prev, "#abc/ids"); err == nil {
		t.Fatal("expected non-integer-index error")
	}
}

func TestResolveBackRef_MissingField(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/missing"); err == nil {
		t.Fatal("expected missing-field error")
	}
}

func TestResolveBackRef_MissingNestedField(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"list":[{"id":"x"}]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/list/0/missing"); err == nil {
		t.Fatal("expected missing-nested-field error")
	}
}

func TestResolveBackRef_ArrayIndexOutOfRange(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"list":[{"id":"x"}]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/list/5"); err == nil {
		t.Fatal("expected array-index-out-of-range error")
	}
}

func TestResolveBackRef_NegativeArrayIndex(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"list":[{"id":"x"}]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/list/-1"); err == nil {
		t.Fatal("expected negative-array-index error")
	}
}

func TestResolveBackRef_NonNumericIndexIntoArray(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"list":[{"id":"x"}]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/list/foo"); err == nil {
		t.Fatal("expected non-numeric-index-into-array error")
	}
}

func TestResolveBackRef_IndexIntoScalar(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"count":42}`),
	}
	if _, err := ResolveBackRef(prev, "#0/count/x"); err == nil {
		t.Fatal("expected cannot-index-scalar error")
	}
}

func TestResolveBackRef_IndexIntoString(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"name":"alice"}`),
	}
	if _, err := ResolveBackRef(prev, "#0/name/0"); err == nil {
		t.Fatal("expected cannot-index-string error")
	}
}

func TestResolveBackRef_IndexIntoNull(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"value":null}`),
	}
	if _, err := ResolveBackRef(prev, "#0/value/x"); err == nil {
		t.Fatal("expected cannot-index-null error")
	}
}

func TestResolveBackRef_TrailingSlash(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	if _, err := ResolveBackRef(prev, "#0/ids/"); err == nil {
		t.Fatal("expected trailing-slash error")
	}
}

func TestResolveBackRef_EmptyMidSegment(t *testing.T) {
	prev := []MethodResponse{
		mkResp(t, "Email/query", "0", `{"ids":["a"]}`),
	}
	if _, err := ResolveBackRef(prev, "#0//ids"); err == nil {
		t.Fatal("expected empty-segment error")
	}
}

func TestResolveBackRef_DepthCap(t *testing.T) {
	// Build a path with 17 segments, one past the 16-cap. The actual
	// payload doesn't matter -- the cap is checked before walking.
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"k":1}`),
	}
	parts := make([]string, 17)
	for i := range parts {
		parts[i] = "k"
	}
	ref := "#0/" + strings.Join(parts, "/")
	if _, err := ResolveBackRef(prev, ref); err == nil {
		t.Fatal("expected depth-cap error")
	}
}

func TestResolveBackRef_DepthAtCap(t *testing.T) {
	// 16 segments is allowed. We don't have a 16-deep object so we
	// expect a missing-field error, not the cap error.
	prev := []MethodResponse{
		mkResp(t, "Email/get", "0", `{"k":1}`),
	}
	parts := make([]string, 16)
	for i := range parts {
		parts[i] = "k"
	}
	ref := "#0/" + strings.Join(parts, "/")
	_, err := ResolveBackRef(prev, ref)
	if err == nil {
		t.Fatal("expected missing-field error at deep walk")
	}
	if strings.Contains(err.Error(), "exceeds max") {
		t.Fatalf("did not expect cap error at exactly 16 segments: %v", err)
	}
}

func TestResolveBackRef_NilBase(t *testing.T) {
	// MethodResponse[1] = nil triggers the rawArgs nil branch.
	prev := []MethodResponse{
		{"X", nil, "0"},
	}
	if _, err := ResolveBackRef(prev, "#0"); err == nil {
		t.Fatal("expected nil-base error")
	}
}

func TestResolveBackRef_NonRawArgs(t *testing.T) {
	// rawArgs falls back to json.Marshal when the args slot isn't a
	// RawMessage. This lets test fixtures use native Go values.
	prev := []MethodResponse{
		{"X", map[string]any{"ids": []string{"a", "b"}}, "0"},
	}
	got, err := ResolveBackRef(prev, "#0/ids/1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Trim(string(got), `"`) != "b" {
		t.Fatalf("got=%s", got)
	}
}

// TestMethodResponse_JSONShape pins the on-wire shape: a method
// response MUST marshal as a 3-element JSON array, NOT as an object.
// Future refactors that swap the underlying type must keep this true
// or every JMAP client breaks.
func TestMethodResponse_JSONShape(t *testing.T) {
	mr := MethodResponse{"Echo/say", json.RawMessage(`{"x":1}`), "c0"}
	b, err := json.Marshal(mr)
	if err != nil {
		t.Fatal(err)
	}
	want := `["Echo/say",{"x":1},"c0"]`
	if string(b) != want {
		t.Fatalf("marshal\n got=%s\nwant=%s", b, want)
	}

	// Round-trip: unmarshal into [3]json.RawMessage and confirm each
	// slot has the right bytes. This is what JMAP clients do.
	var slots [3]json.RawMessage
	if err := json.Unmarshal(b, &slots); err != nil {
		t.Fatalf("unmarshal as array: %v", err)
	}
	if strings.Trim(string(slots[0]), `"`) != "Echo/say" {
		t.Fatalf("slot 0: %s", slots[0])
	}
	if string(slots[1]) != `{"x":1}` {
		t.Fatalf("slot 1: %s", slots[1])
	}
	if strings.Trim(string(slots[2]), `"`) != "c0" {
		t.Fatalf("slot 2: %s", slots[2])
	}
}
