package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

var ErrAgentPush = errors.New("agent provisioning did not complete")

// ErrAgentPushRejected: the agent answered that a change failed. It may have
// stored the change all the same, when only one stage of it failed.
var ErrAgentPushRejected = errors.New("agent rejected provisioning")

// maxAgentRejectionMessage bounds the agent's text kept with a rejection.
const maxAgentRejectionMessage = 512

// agentRejection is a change the agent answered with Success=false. Its
// text stays the generic one; message keeps the agent's own reason for the
// callers that report it (DNS publication).
type agentRejection struct {
	change  agentv1.ChangeType
	message string
}

func newAgentRejection(change agentv1.ChangeType, message string) *agentRejection {
	message = strings.ToValidUTF8(message, "?")
	// Publication errors are PostgreSQL text, which cannot store NUL even
	// though it is valid UTF-8 and allowed in a protobuf string.
	message = strings.ReplaceAll(message, "\x00", "?")
	if len(message) > maxAgentRejectionMessage {
		message = strings.ToValidUTF8(message[:maxAgentRejectionMessage], "")
	}
	return &agentRejection{change: change, message: message}
}

func (e *agentRejection) Error() string { return fmt.Sprintf("%s: %s", ErrAgentPushRejected, e.change) }

func (e *agentRejection) Unwrap() error { return ErrAgentPushRejected }

type pushErrorsKey struct{}
type backgroundPushKey struct{}
type pushErrors struct {
	mu  sync.Mutex
	err error
}

func recordPushError(ctx context.Context, err error) {
	if pending, ok := ctx.Value(pushErrorsKey{}).(*pushErrors); ok {
		pending.add(err)
	}
}

func (p *pushErrors) add(err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = errors.Join(p.err, err)
}

// SynchronousAgentPushes makes dependent background work wait for provisioning
// and collect failures. HTTP event emitters keep their asynchronous behavior.
func SynchronousAgentPushes(ctx context.Context) (context.Context, func() error) {
	p := &pushErrors{}
	return context.WithValue(ctx, pushErrorsKey{}, p), func() error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.err == nil {
			return nil
		}
		return errors.Join(ErrAgentPush, p.err)
	}
}

// AwaitedAgentPushes delivers the pushes started under the returned context
// before Emit returns, in order, and collects their errors like
// SynchronousAgentPushes. It is for a caller that must wait for the node,
// but only reports a failure: a failed push still schedules the account
// repair, as a background push does.
func AwaitedAgentPushes(ctx context.Context) (context.Context, func() error) {
	return backgroundAgentPushes(ctx)
}

// Internal ordering needs synchronous delivery, but has no waiting caller
// to recover a lost push. Preserve that distinction through nested batches.
func backgroundAgentPushes(ctx context.Context) (context.Context, func() error) {
	return SynchronousAgentPushes(context.WithValue(ctx, backgroundPushKey{}, true))
}

type orderedPushesKey struct{}

// orderedPushes holds the agent pushes started under one
// OrderedAgentPushes context until the batch runs.
type orderedPushes struct {
	mu    sync.Mutex
	spawn func(func())
	jobs  []func(context.Context)
	after func()
	ran   bool
}

// OrderedAgentPushes holds the agent pushes that event handlers start under
// the returned context. run starts them as one background job that pushes
// them one after another, in the order they were started. An HTTP handler
// uses it when changes must be attempted in order without waiting for the
// node. A failed push does not stop the batch: an unrelated tenant stage can
// fail after the requested change was applied, and unsent deletions have no
// automatic retry.
func OrderedAgentPushes(ctx context.Context) (context.Context, func()) {
	q := &orderedPushes{}
	return context.WithValue(ctx, orderedPushesKey{}, q), func() {
		q.mu.Lock()
		jobs, spawn, after := q.jobs, q.spawn, q.after
		q.jobs, q.ran = nil, true
		q.mu.Unlock()
		if len(jobs) == 0 {
			return
		}
		spawn(func() {
			for _, job := range jobs {
				ctx, result := backgroundAgentPushes(context.Background())
				job(ctx)
				if err := result(); err != nil {
					slog.WarnContext(ctx, "ordered agent push failed", "error", err)
				}
			}
			if after != nil {
				after()
			}
		})
	}
}

// AfterOrderedPushes sets what the batch of ctx, from OrderedAgentPushes,
// does after its last push, whatever came of the pushes. A batch without any
// push does not do it.
func AfterOrderedPushes(ctx context.Context, after func()) {
	if q, ok := ctx.Value(orderedPushesKey{}).(*orderedPushes); ok {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.after = after
	}
}

// deferAgentPush adds job to ctx's ordered batch and reports whether it
// did. A push started after the batch ran is not held. The batch starts
// with the spawn of its first job.
func deferAgentPush(ctx context.Context, spawn func(func()), job func(context.Context)) bool {
	q, ok := ctx.Value(orderedPushesKey{}).(*orderedPushes)
	if !ok {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ran {
		return false
	}
	if q.spawn == nil {
		q.spawn = spawn
	}
	q.jobs = append(q.jobs, job)
	return true
}
