package service

import (
	"context"
	"log/slog"
	"sync"

	"github.com/google/uuid"
)

// nodeResyncParallel caps the resyncs running at once, so many nodes coming
// back together queue rather than all replaying at the same time.
const nodeResyncParallel = 4

// NodeResyncer re-sends a node's whole configuration, as the admin Push
// Config action does, when its agent comes back after an outage or a
// restart. A change made while the agent was unreachable failed to reach
// it, and the agent's own drift pass only repairs what it already knows.
//
// It runs off the heartbeat request path, one resync per node at a time and
// at most nodeResyncParallel in all; requests that arrive during a run queue
// one more run, and runs beyond the cap wait for a slot. Requests live in
// memory: a panel that stops before a resync finishes leaves the rest to
// the account repairer and the orphan scan.
type NodeResyncer struct {
	push   func(context.Context, uuid.UUID) error
	logger *slog.Logger

	mu sync.Mutex
	// again holds the nodes with a run in progress, and whether another
	// was requested meanwhile.
	again map[uuid.UUID]bool
	// slots holds one token per running resync.
	slots chan struct{}

	// spawn starts a run; tests wait for it.
	spawn func(func())
}

// NewNodeResyncer builds a resyncer that runs push, normally
// NodePushService.PushNodeState, for each requested node.
func NewNodeResyncer(push func(context.Context, uuid.UUID) error, logger *slog.Logger) *NodeResyncer {
	if logger == nil {
		logger = slog.Default()
	}
	return &NodeResyncer{
		push:   push,
		logger: logger,
		again:  make(map[uuid.UUID]bool),
		slots:  make(chan struct{}, nodeResyncParallel),
		spawn:  func(f func()) { go f() },
	}
}

// Schedule requests a resync of nodeID and returns at once.
func (r *NodeResyncer) Schedule(nodeID uuid.UUID) {
	r.mu.Lock()
	if _, running := r.again[nodeID]; running {
		r.again[nodeID] = true
		r.mu.Unlock()
		return
	}
	r.again[nodeID] = false
	r.mu.Unlock()
	r.spawn(func() { r.run(nodeID) })
}

func (r *NodeResyncer) run(nodeID uuid.UUID) {
	for {
		r.slots <- struct{}{}
		// Each push inside the resync carries its own timeout.
		err := r.push(context.Background(), nodeID)
		<-r.slots
		if err != nil {
			r.logger.Error("node resync after agent return failed", "node_id", nodeID, "error", err)
		} else {
			r.logger.Info("node resynced after agent return", "node_id", nodeID)
		}
		r.mu.Lock()
		if !r.again[nodeID] {
			delete(r.again, nodeID)
			r.mu.Unlock()
			return
		}
		r.again[nodeID] = false
		r.mu.Unlock()
	}
}
