package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
)

// Transport limits. These are intentionally conservative defaults; the
// dispatcher reads at most MaxBodyBytes+1 from the request body so a
// hostile client cannot stream gigabytes of JSON at us. MaxMethodCalls
// caps the per-batch fan-out;
// JMAP clients in practice issue at most a handful of calls per request
// and a 32-call ceiling still lets composite operations (list folders,
// then fetch ten threads in parallel) succeed.
const (
	MaxBodyBytes   int64 = 1 << 20 // 1 MiB
	MaxMethodCalls       = 32
)

// Sentinel problem types. These appear in the "type" field of the
// problem+json document so the frontend can branch on them without
// parsing free-form English. Keep them URN-shaped to match how the
// spec frames JMAP capability identifiers; they are stable contract.
const (
	ProblemUnknownMethod   = "urn:phpanel:webmail:problem:unknownMethod"
	ProblemBackRef         = "urn:phpanel:webmail:problem:backReference"
	ProblemInvalidArgs     = "urn:phpanel:webmail:problem:invalidArguments"
	ProblemInternal        = "urn:phpanel:webmail:problem:internalError"
	ProblemUnavailable     = "urn:phpanel:webmail:problem:serviceUnavailable"
	ProblemBatchTooLarge   = "urn:phpanel:webmail:problem:batchTooLarge"
	ProblemBadRequest      = "urn:phpanel:webmail:problem:badRequest"
	ProblemRequestTooLarge = "urn:phpanel:webmail:problem:requestTooLarge"
)

// Problem is the RFC 7807 problem document we surface for top-level
// failures (decode errors, oversized batches) and for per-method
// errors. We omit the "instance" field because callIDs already serve
// that purpose at the method level.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Error makes Problem usable as an error, which lets handlers return
// Problem-typed errors directly (e.g. for argument validation) and
// have the dispatcher pass them through unchanged.
func (p *Problem) Error() string {
	if p.Detail != "" {
		return p.Title + ": " + p.Detail
	}
	return p.Title
}

// Handler is the function signature every domain method must satisfy.
// args is the raw, already-back-reference-resolved JSON object passed
// as the second element of the call tuple. Handlers SHOULD return a
// *Problem on error so the dispatcher can surface a meaningful
// problem type; any other error is wrapped as ProblemInternal.
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Dispatcher routes JMAP-shape RPC calls to registered Handlers.
//
// Concurrency model: Register MUST only be called during application
// startup before any Dispatch call. The handler map is then treated as
// read-only and is safe to read concurrently from any number of
// goroutines without a lock -- Go's map invariant is that
// concurrent-read-only access is data-race free. Mutating the map
// after the first Dispatch is a programmer error and will race; we do
// not guard against it because adding a mutex on the hot path to
// protect a phase-transition we control is the wrong tradeoff.
type Dispatcher struct {
	handlers map[string]Handler
	logger   *slog.Logger
}

// NewDispatcher constructs an empty Dispatcher.
func NewDispatcher() *Dispatcher {
	return newDispatcher(slog.Default())
}

func newDispatcher(logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Dispatcher{
		handlers: make(map[string]Handler),
		logger:   logger,
	}
}

// Register associates name with h. NOT goroutine-safe -- see the
// concurrency note on Dispatcher. Replacing an existing handler is
// allowed (last-write-wins) so test helpers can override production
// wiring; production code should never trigger this in practice.
func (d *Dispatcher) Register(name string, h Handler) {
	d.handlers[name] = h
}

// Request is the on-wire JMAP-envelope request body.
type Request struct {
	Using       []string          `json:"using"`
	MethodCalls []json.RawMessage `json:"method_calls"`
}

// Response is the JMAP-envelope response body. SessionState is left
// empty here; later tasks layer it in from the session middleware.
type Response struct {
	MethodResponses []MethodResponse `json:"method_responses"`
	SessionState    string           `json:"session_state,omitempty"`
}

// Dispatch decodes a JMAP envelope from body and executes every
// method_call against the registered handlers, in order, threading
// each call's result into the back-reference resolver so subsequent
// calls can reference earlier results via "#N/path".
//
// Return contract:
//   - On a transport-level failure (oversized body, malformed JSON,
//     batch length out of bounds) Dispatch returns a *Problem error.
//     The HTTP handler should serialise it as the response body with
//     Content-Type: application/problem+json and the Problem.Status.
//   - On any successful decode -- even if every method call errors --
//     Dispatch returns (Response, nil). Per-method errors live inside
//     MethodResponses as a Problem object in the args slot.
//
// A handler that panics is recovered: the panic is logged with stack
// trace and surfaced as a ProblemInternal method-level error. The
// dispatcher never lets a panic escape into the HTTP server.
func (d *Dispatcher) Dispatch(ctx context.Context, body io.Reader) (Response, error) {
	req, reqErr := decodeRequest(body)
	if reqErr != nil {
		return Response{}, reqErr
	}
	if len(req.MethodCalls) > MaxMethodCalls {
		return Response{}, &Problem{
			Type:   ProblemBatchTooLarge,
			Title:  "too many method calls",
			Status: 413,
			Detail: fmt.Sprintf("got %d calls, max %d", len(req.MethodCalls), MaxMethodCalls),
		}
	}

	out := Response{MethodResponses: make([]MethodResponse, 0, len(req.MethodCalls))}
	for i, rawCall := range req.MethodCalls {
		call, callProblem := parseMethodCall(i, rawCall)
		if callProblem != nil {
			out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, callProblem))
			continue
		}
		resolved, err := resolveRefs(call.args, out.MethodResponses)
		if err != nil {
			var p *Problem
			if errors.As(err, &p) {
				out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, p))
				continue
			}
			out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, &Problem{
				Type:   ProblemBackRef,
				Title:  "back-reference resolution failed",
				Detail: err.Error(),
			}))
			continue
		}
		h, ok := d.handlers[call.name]
		if !ok {
			out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, &Problem{
				Type:   ProblemUnknownMethod,
				Title:  "unknown method",
				Detail: call.name,
			}))
			continue
		}
		result, handlerErr := d.callHandler(ctx, call.name, h, resolved)
		if handlerErr != nil {
			var p *Problem
			if errors.As(handlerErr, &p) {
				out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, p))
			} else {
				out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, &Problem{
					Type:  ProblemInternal,
					Title: "handler failed",
				}))
			}
			continue
		}
		// Handlers may return a json.RawMessage directly (zero-copy
		// path) or any value the standard encoder accepts.
		var encoded json.RawMessage
		if rm, ok := result.(json.RawMessage); ok {
			encoded = rm
		} else {
			b, err := json.Marshal(result)
			if err != nil {
				out.MethodResponses = append(out.MethodResponses, problemResponse(call.name, call.callID, &Problem{
					Type:  ProblemInternal,
					Title: "could not encode handler result",
				}))
				continue
			}
			encoded = b
		}
		out.MethodResponses = append(out.MethodResponses, MethodResponse{call.name, encoded, call.callID})
	}
	return out, nil
}

func decodeRequest(body io.Reader) (Request, *Problem) {
	if body == nil {
		return Request{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "missing request body",
			Status: 400,
		}
	}
	data, err := io.ReadAll(io.LimitReader(body, MaxBodyBytes+1))
	if err != nil {
		return Request{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "could not read request body",
			Status: 400,
			Detail: err.Error(),
		}
	}
	if int64(len(data)) > MaxBodyBytes {
		return Request{}, &Problem{
			Type:   ProblemRequestTooLarge,
			Title:  "request body too large",
			Status: 413,
			Detail: fmt.Sprintf("max %d bytes", MaxBodyBytes),
		}
	}

	var req Request
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return Request{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed request body",
			Status: 400,
			Detail: err.Error(),
		}
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		detail := "request body must contain one JSON value"
		if err != nil {
			detail = err.Error()
		}
		return Request{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed request body",
			Status: 400,
			Detail: detail,
		}
	}
	if req.MethodCalls == nil {
		return Request{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed request body",
			Status: 400,
			Detail: "method_calls must be an array",
		}
	}
	return req, nil
}

type methodCall struct {
	name   string
	args   json.RawMessage
	callID string
}

func parseMethodCall(index int, raw json.RawMessage) (methodCall, *Problem) {
	var slots []json.RawMessage
	if err := json.Unmarshal(raw, &slots); err != nil {
		return methodCall{}, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed method call tuple",
			Detail: fmt.Sprintf("call %d: method call must be a 3-element array", index),
		}
	}
	call := methodCall{}
	if len(slots) > 0 {
		call.name = stringSlot(slots[0])
	}
	if len(slots) > 2 {
		call.callID = stringSlot(slots[2])
	}
	if len(slots) != 3 {
		return call, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed method call tuple",
			Detail: fmt.Sprintf("call %d: method call has %d elements, want 3", index, len(slots)),
		}
	}

	if call.name == "" {
		return call, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed method call tuple",
			Detail: fmt.Sprintf("call %d: name must be a non-empty string", index),
		}
	}
	if call.callID == "" {
		return call, &Problem{
			Type:   ProblemBadRequest,
			Title:  "malformed method call tuple",
			Detail: fmt.Sprintf("call %d: callID must be a non-empty string", index),
		}
	}
	call.args = append(json.RawMessage(nil), slots[1]...)
	return call, nil
}

func stringSlot(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// callHandler isolates the panic-recovery boundary so the main loop
// stays readable. A panicking handler is logged at error level with
// its stack trace and converted to a returned error; the dispatcher
// then wraps that into ProblemInternal.
func (d *Dispatcher) callHandler(ctx context.Context, name string, h Handler, args json.RawMessage) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.ErrorContext(ctx, "webmail rpc: handler panic",
				slog.String("method", name),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
			err = fmt.Errorf("panic in handler %s", name)
		}
	}()
	return h(ctx, args)
}

// resolveRefs walks the top-level fields of an args object and
// replaces any string of the form "#N/..." with the JSON value it
// resolves to in prev. The args slot must be a JSON object because
// JMAP method arguments are named arguments; arrays, scalars, and null
// are rejected before handlers see them.
//
// Only string values that BEGIN with '#' are treated as references.
// Literal '#'-prefixed values are escaped as '##...'; the resolver
// strips one leading '#' and leaves the rest as ordinary string data.
func resolveRefs(args json.RawMessage, prev []MethodResponse) (json.RawMessage, error) {
	if !looksLikeJSONObject(args) {
		return nil, &Problem{
			Type:   ProblemInvalidArgs,
			Title:  "invalid arguments",
			Detail: "args must be a JSON object",
		}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return nil, fmt.Errorf("decode args object: %w", err)
	}
	changed := false
	for k, v := range m {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			continue
		}
		if len(s) == 0 || s[0] != '#' {
			continue
		}
		if len(s) > 1 && s[1] == '#' {
			escaped, err := json.Marshal(s[1:])
			if err != nil {
				return nil, fmt.Errorf("arg %q: encode escaped literal: %w", k, err)
			}
			m[k] = escaped
			changed = true
			continue
		}
		resolved, err := ResolveBackRef(prev, s)
		if err != nil {
			return nil, fmt.Errorf("arg %q: %w", k, err)
		}
		m[k] = resolved
		changed = true
	}
	if !changed {
		return args, nil
	}
	return json.Marshal(m)
}

// looksLikeJSONObject returns true if raw, after leading whitespace,
// begins with '{'. We use this rather than attempting an unmarshal so
// "args is not an object" can be a fast, allocation-free check (and
// keeps the linter happy about the err-is-non-nil / return-nil split
// that an unmarshal-based check produces).
func looksLikeJSONObject(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

// problemResponse builds the MethodResponse tuple for a per-call
// failure. The args slot carries the Problem document so clients can
// branch on Problem.Type without inspecting a separate channel.
func problemResponse(name, callID string, p *Problem) MethodResponse {
	body, err := json.Marshal(p)
	if err != nil {
		// json.Marshal on Problem can only fail if the struct grows
		// an un-marshalable field. Fall back to a minimal payload so
		// the response is still well-formed JSON.
		body = []byte(`{"type":"` + ProblemInternal + `","title":"problem encode failed"}`)
	}
	return MethodResponse{name, json.RawMessage(body), callID}
}
