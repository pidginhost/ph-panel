package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// quietDispatcher builds a Dispatcher whose logger discards everything
// so test runs stay clean. Tests that want to observe log output build
// their own slog handler.
func quietDispatcher() *Dispatcher {
	return newDispatcher(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func methodProblem(t *testing.T, resp Response, index int) Problem {
	t.Helper()
	if len(resp.MethodResponses) <= index {
		t.Fatalf("responses len=%d, need index %d", len(resp.MethodResponses), index)
	}
	raw, ok := resp.MethodResponses[index][1].(json.RawMessage)
	if !ok {
		t.Fatalf("problem args slot type=%T", resp.MethodResponses[index][1])
	}
	var p Problem
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDispatcher_RoundTrip(t *testing.T) {
	d := quietDispatcher()
	d.Register("Echo/say", func(ctx context.Context, args json.RawMessage) (any, error) {
		var in struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, err
		}
		return map[string]string{"echo": in.Msg}, nil
	})

	req := strings.NewReader(`{
		"using": ["urn:phpanel:webmail:core"],
		"method_calls": [
			["Echo/say", {"msg":"hi"}, "0"],
			["Echo/say", {"msg":"#0/echo"}, "1"]
		]
	}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.MethodResponses) != 2 {
		t.Fatalf("responses: %+v", resp.MethodResponses)
	}
	body, _ := json.Marshal(resp.MethodResponses[1][1])
	if !strings.Contains(string(body), `"echo":"hi"`) {
		t.Fatalf("ref not resolved: %s", body)
	}
}

func TestDispatcher_UnknownMethod(t *testing.T) {
	d := quietDispatcher()
	req := strings.NewReader(`{"using":[],"method_calls":[["Foo/bar",{},"0"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.MethodResponses) != 1 {
		t.Fatalf("len=%d", len(resp.MethodResponses))
	}
	mr := resp.MethodResponses[0]
	if mr[0] != "Foo/bar" {
		t.Fatalf("name=%v", mr[0])
	}
	var p Problem
	raw, _ := mr[1].(json.RawMessage)
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.Type != ProblemUnknownMethod {
		t.Fatalf("type=%q want %q", p.Type, ProblemUnknownMethod)
	}
}

func TestDispatcher_HandlerErrorPlain(t *testing.T) {
	d := quietDispatcher()
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		return nil, errors.New("kaboom")
	})
	req := strings.NewReader(`{"using":[],"method_calls":[["X/y",{},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var p Problem
	_ = json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p)
	if p.Type != ProblemInternal {
		t.Fatalf("type=%q", p.Type)
	}
	if p.Detail != "" {
		t.Fatalf("plain handler error leaked detail: %q", p.Detail)
	}
}

func TestDispatcher_HandlerErrorProblem(t *testing.T) {
	d := quietDispatcher()
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		return nil, &Problem{Type: ProblemInvalidArgs, Title: "bad", Detail: "missing foo"}
	})
	req := strings.NewReader(`{"using":[],"method_calls":[["X/y",{},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var p Problem
	_ = json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p)
	if p.Type != ProblemInvalidArgs {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_HandlerPanicRecovered(t *testing.T) {
	d := quietDispatcher()
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		panic("boom")
	})
	req := strings.NewReader(`{"using":[],"method_calls":[["X/y",{},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatalf("dispatch should NOT propagate panic: %v", err)
	}
	if len(resp.MethodResponses) != 1 {
		t.Fatalf("len=%d", len(resp.MethodResponses))
	}
	var p Problem
	_ = json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p)
	if p.Type != ProblemInternal {
		t.Fatalf("type=%q", p.Type)
	}
	if p.Detail != "" {
		t.Fatalf("panic leaked detail: %q", p.Detail)
	}
}

func TestDispatcher_BackRefError(t *testing.T) {
	d := quietDispatcher()
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	// "#5" references a slot that doesn't exist.
	req := strings.NewReader(`{"using":[],"method_calls":[["X/y",{"who":"#5/x"},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var p Problem
	_ = json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p)
	if p.Type != ProblemBackRef {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_BackRefLiteralHashRequiresEscape(t *testing.T) {
	d := quietDispatcher()
	called := false
	d.Register("Echo/args", func(ctx context.Context, args json.RawMessage) (any, error) {
		called = true
		return args, nil
	})

	req := strings.NewReader(`{"using":[],"method_calls":[["Echo/args",{"subject":"#todo"},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("handler ran for invalid back-reference")
	}
	p := methodProblem(t, resp, 0)
	if p.Type != ProblemBackRef {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_BackRefEscapedLiteralHash(t *testing.T) {
	for _, tc := range []struct {
		name          string
		methodCalls   string
		responseIndex int
		wantSubject   string
	}{
		{
			name:          "plain literal",
			methodCalls:   `["Echo/args",{"subject":"##todo"},"0"]`,
			responseIndex: 0,
			wantSubject:   "#todo",
		},
		{
			name:          "reference-shaped literal",
			methodCalls:   `["Seed/get",{},"0"],["Echo/args",{"subject":"##0/ids"},"1"]`,
			responseIndex: 1,
			wantSubject:   "#0/ids",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := quietDispatcher()
			d.Register("Seed/get", func(ctx context.Context, args json.RawMessage) (any, error) {
				return map[string]any{"ids": []string{"resolved"}}, nil
			})
			d.Register("Echo/args", func(ctx context.Context, args json.RawMessage) (any, error) {
				return args, nil
			})

			req := strings.NewReader(`{"using":[],"method_calls":[` + tc.methodCalls + `]}`)
			resp, err := d.Dispatch(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.MethodResponses) <= tc.responseIndex {
				t.Fatalf("responses: %+v", resp.MethodResponses)
			}
			var got struct {
				Subject string `json:"subject"`
			}
			if err := json.Unmarshal(resp.MethodResponses[tc.responseIndex][1].(json.RawMessage), &got); err != nil {
				t.Fatal(err)
			}
			if got.Subject != tc.wantSubject {
				t.Fatalf("subject=%q want %q", got.Subject, tc.wantSubject)
			}
		})
	}
}

func TestDispatcher_MalformedJSON(t *testing.T) {
	d := quietDispatcher()
	_, err := d.Dispatch(context.Background(), strings.NewReader(`{not json`))
	if err == nil {
		t.Fatal("expected error")
	}
	var p *Problem
	if !errors.As(err, &p) {
		t.Fatalf("err not Problem: %v", err)
	}
	if p.Type != ProblemBadRequest {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_UnknownTopLevelField(t *testing.T) {
	// DisallowUnknownFields rejects shapes the spec doesn't define.
	d := quietDispatcher()
	_, err := d.Dispatch(context.Background(), strings.NewReader(
		`{"using":[],"method_calls":[],"surprise":1}`,
	))
	if err == nil {
		t.Fatal("expected error for unknown field")
	}
}

func TestDispatcher_MethodCallsRequired(t *testing.T) {
	d := quietDispatcher()
	for _, body := range []string{
		`{"using":[]}`,
		`{"using":[],"method_calls":null}`,
	} {
		_, err := d.Dispatch(context.Background(), strings.NewReader(body))
		if err == nil {
			t.Fatalf("expected error for body %s", body)
		}
		var p *Problem
		if !errors.As(err, &p) {
			t.Fatalf("err not Problem: %v", err)
		}
		if p.Type != ProblemBadRequest {
			t.Fatalf("type=%q", p.Type)
		}
	}
}

func TestDispatcher_TrailingJSONRejected(t *testing.T) {
	d := quietDispatcher()
	_, err := d.Dispatch(context.Background(), strings.NewReader(
		`{"using":[],"method_calls":[]} {"using":[],"method_calls":[]}`,
	))
	if err == nil {
		t.Fatal("expected error for trailing JSON value")
	}
	var p *Problem
	if !errors.As(err, &p) {
		t.Fatalf("err not Problem: %v", err)
	}
	if p.Type != ProblemBadRequest {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_BodyTooLarge(t *testing.T) {
	d := quietDispatcher()
	_, err := d.Dispatch(context.Background(), strings.NewReader(strings.Repeat(" ", int(MaxBodyBytes)+1)))
	if err == nil {
		t.Fatal("expected request-too-large error")
	}
	var p *Problem
	if !errors.As(err, &p) {
		t.Fatalf("err not Problem: %v", err)
	}
	if p.Type != ProblemRequestTooLarge {
		t.Fatalf("type=%q", p.Type)
	}
	if p.Status != 413 {
		t.Fatalf("status=%d", p.Status)
	}
}

func TestDispatcher_BatchTooLarge(t *testing.T) {
	d := quietDispatcher()
	calls := make([]string, MaxMethodCalls+1)
	for i := range calls {
		calls[i] = `["X/y",{},"c"]`
	}
	body := `{"using":[],"method_calls":[` + strings.Join(calls, ",") + `]}`
	_, err := d.Dispatch(context.Background(), strings.NewReader(body))
	if err == nil {
		t.Fatal("expected batch-too-large error")
	}
	var p *Problem
	if !errors.As(err, &p) {
		t.Fatalf("err not Problem: %v", err)
	}
	if p.Type != ProblemBatchTooLarge {
		t.Fatalf("type=%q", p.Type)
	}
	if p.Status != 413 {
		t.Fatalf("status=%d", p.Status)
	}
}

func TestDispatcher_BatchAtCap(t *testing.T) {
	d := quietDispatcher()
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		return map[string]int{"n": 1}, nil
	})
	calls := make([]string, MaxMethodCalls)
	for i := range calls {
		calls[i] = `["X/y",{},"c"]`
	}
	body := `{"using":[],"method_calls":[` + strings.Join(calls, ",") + `]}`
	resp, err := d.Dispatch(context.Background(), strings.NewReader(body))
	if err != nil {
		t.Fatalf("at-cap should succeed: %v", err)
	}
	if len(resp.MethodResponses) != MaxMethodCalls {
		t.Fatalf("len=%d", len(resp.MethodResponses))
	}
}

func TestDispatcher_BadCallTuple(t *testing.T) {
	d := quietDispatcher()
	// Empty name + empty callID. Must produce a per-call problem,
	// not a top-level decode error.
	req := strings.NewReader(`{"using":[],"method_calls":[["",{},""]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.MethodResponses) != 1 {
		t.Fatalf("len=%d", len(resp.MethodResponses))
	}
	var p Problem
	_ = json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p)
	if p.Type != ProblemBadRequest {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_RejectsExtraTupleElement(t *testing.T) {
	d := quietDispatcher()
	called := false
	d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
		called = true
		return map[string]bool{"ok": true}, nil
	})
	req := strings.NewReader(`{"using":[],"method_calls":[["X/y",{},"c","ignored"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("handler ran for malformed tuple")
	}
	if len(resp.MethodResponses) != 1 {
		t.Fatalf("len=%d", len(resp.MethodResponses))
	}
	if resp.MethodResponses[0][0] != "X/y" || resp.MethodResponses[0][2] != "c" {
		t.Fatalf("correlation tuple: %+v", resp.MethodResponses[0])
	}
	var p Problem
	if err := json.Unmarshal(resp.MethodResponses[0][1].(json.RawMessage), &p); err != nil {
		t.Fatal(err)
	}
	if p.Type != ProblemBadRequest {
		t.Fatalf("type=%q", p.Type)
	}
}

func TestDispatcher_RejectsNonObjectArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
	}{
		{name: "null", args: `null`},
		{name: "array", args: `[]`},
		{name: "string", args: `"x"`},
		{name: "number", args: `1`},
		{name: "boolean", args: `true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := quietDispatcher()
			called := false
			d.Register("X/y", func(ctx context.Context, args json.RawMessage) (any, error) {
				called = true
				return map[string]bool{"ok": true}, nil
			})

			req := strings.NewReader(`{"using":[],"method_calls":[["X/y",` + tc.args + `,"c"]]}`)
			resp, err := d.Dispatch(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if called {
				t.Fatal("handler ran for invalid args slot")
			}
			if len(resp.MethodResponses) != 1 {
				t.Fatalf("len=%d", len(resp.MethodResponses))
			}
			if resp.MethodResponses[0][0] != "X/y" || resp.MethodResponses[0][2] != "c" {
				t.Fatalf("correlation tuple: %+v", resp.MethodResponses[0])
			}
			p := methodProblem(t, resp, 0)
			if p.Type != ProblemInvalidArgs {
				t.Fatalf("type=%q", p.Type)
			}
			if !strings.Contains(p.Detail, "JSON object") {
				t.Fatalf("detail=%q", p.Detail)
			}
		})
	}
}

func TestDispatcher_RawMessageResultPassthrough(t *testing.T) {
	d := quietDispatcher()
	// If a handler returns a json.RawMessage, the dispatcher must
	// embed it verbatim (zero re-encode) so handlers can stream
	// pre-built JSON.
	d.Register("X/raw", func(ctx context.Context, args json.RawMessage) (any, error) {
		return json.RawMessage(`{"raw":true,"n":7}`), nil
	})
	req := strings.NewReader(`{"using":[],"method_calls":[["X/raw",{},"c"]]}`)
	resp, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	body := resp.MethodResponses[0][1].(json.RawMessage)
	if string(body) != `{"raw":true,"n":7}` {
		t.Fatalf("body=%s", body)
	}
}

func TestDispatcher_ResponseShapeIsJSON(t *testing.T) {
	// End-to-end shape check: the Response marshals as an object with
	// method_responses (array of 3-tuples). Catches accidental
	// regressions in MethodResponse marshaling.
	d := quietDispatcher()
	d.Register("Echo/say", func(ctx context.Context, args json.RawMessage) (any, error) {
		return map[string]string{"echo": "ok"}, nil
	})
	resp, err := d.Dispatch(context.Background(), strings.NewReader(
		`{"using":[],"method_calls":[["Echo/say",{"msg":"x"},"c0"]]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"method_responses":[["Echo/say",{"echo":"ok"},"c0"]]`) {
		t.Fatalf("wire shape: %s", b)
	}
}

// TestDispatcher_ConcurrentDispatch hammers a single Dispatcher with
// many goroutines calling overlapping methods. The handler map is
// populated before any goroutine starts, then never mutated. With
// `go test -race` this fails fast if Register/Dispatch ever introduce
// a data race on the handler map.
func TestDispatcher_ConcurrentDispatch(t *testing.T) {
	d := quietDispatcher()

	var aHits, bHits, cHits int64
	d.Register("M/a", func(ctx context.Context, args json.RawMessage) (any, error) {
		atomic.AddInt64(&aHits, 1)
		return map[string]string{"who": "a"}, nil
	})
	d.Register("M/b", func(ctx context.Context, args json.RawMessage) (any, error) {
		atomic.AddInt64(&bHits, 1)
		return map[string]string{"who": "b"}, nil
	})
	d.Register("M/c", func(ctx context.Context, args json.RawMessage) (any, error) {
		atomic.AddInt64(&cHits, 1)
		return map[string]string{"who": "c"}, nil
	})

	// Each body is exactly two calls so the expected hit count is
	// predictable. The fourth body exercises the back-reference path
	// in-batch -- M/a runs first and produces {"who":"a"}, then M/b
	// receives "#0/who" which resolves to the string "a".
	bodies := []string{
		`{"using":[],"method_calls":[["M/a",{},"0"],["M/b",{},"1"]]}`,
		`{"using":[],"method_calls":[["M/b",{},"0"],["M/c",{},"1"]]}`,
		`{"using":[],"method_calls":[["M/c",{},"0"],["M/a",{},"1"]]}`,
		`{"using":[],"method_calls":[["M/a",{},"0"],["M/b",{"x":"#0/who"},"1"]]}`,
	}

	const workers = 16
	const perWorker = 50

	var wg sync.WaitGroup
	wg.Add(workers)
	errCh := make(chan error, workers)

	for w := 0; w < workers; w++ {
		go func(seed int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				body := bodies[(seed+i)%len(bodies)]
				resp, err := d.Dispatch(context.Background(), strings.NewReader(body))
				if err != nil {
					errCh <- err
					return
				}
				if len(resp.MethodResponses) != 2 {
					errCh <- errors.New("unexpected response count")
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	total := atomic.LoadInt64(&aHits) + atomic.LoadInt64(&bHits) + atomic.LoadInt64(&cHits)
	if total != int64(workers*perWorker*2) {
		t.Fatalf("hit count mismatch: %d", total)
	}
}

func TestProblem_ImplementsError(t *testing.T) {
	// Quick smoke check so the Problem.Error() string contains both
	// title and detail when both are set, which is what tests, logs,
	// and `errors.Is`-shaped callers expect to read.
	p := &Problem{Type: ProblemInternal, Title: "boom", Detail: "x"}
	if !strings.Contains(p.Error(), "boom") || !strings.Contains(p.Error(), "x") {
		t.Fatalf("error string: %q", p.Error())
	}

	bare := &Problem{Type: ProblemInternal, Title: "boom"}
	if bare.Error() != "boom" {
		t.Fatalf("bare error: %q", bare.Error())
	}
}
