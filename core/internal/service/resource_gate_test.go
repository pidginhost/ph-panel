package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Deliveries for different accounts run in parallel only up to the bound,
// and a waiter whose context ends gives up without taking a slot.
func TestResourceGateBoundsDeliveriesAcrossAccounts(t *testing.T) {
	gate := newResourceGate()
	var inside atomic.Int32
	releases := make(chan func(), maxLockedResourceDeliveries+2)
	for range maxLockedResourceDeliveries + 2 {
		go func() {
			release, err := gate.enter(context.Background(), uuid.New())
			if err != nil {
				return
			}
			inside.Add(1)
			releases <- release
		}()
	}
	require.Eventually(t, func() bool { return inside.Load() == maxLockedResourceDeliveries }, 5*time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	require.EqualValues(t, maxLockedResourceDeliveries, inside.Load(), "no delivery may pass a full gate")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := gate.enter(ctx, uuid.New())
	require.ErrorIs(t, err, context.DeadlineExceeded)

	(<-releases)()
	require.Eventually(t, func() bool { return inside.Load() == maxLockedResourceDeliveries+1 }, 5*time.Second, time.Millisecond)
	for range maxLockedResourceDeliveries {
		(<-releases)()
	}
	require.Eventually(t, func() bool { return inside.Load() == maxLockedResourceDeliveries+2 }, 5*time.Second, time.Millisecond)
	(<-releases)()
	gate.mu.Lock()
	defer gate.mu.Unlock()
	require.Empty(t, gate.turns, "finished accounts must not stay in the gate")
}

func TestResourceGateRejectsCanceledContext(t *testing.T) {
	gate := newResourceGate()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	admitted := 0
	for range 100 {
		release, err := gate.enter(ctx, uuid.New())
		if err == nil {
			admitted++
			release()
		} else {
			require.ErrorIs(t, err, context.Canceled)
		}
	}
	require.Zero(t, admitted, "canceled deliveries must never acquire a free slot")
	require.Empty(t, gate.turns)
	require.Empty(t, gate.slots)
}

func TestResourceGateCanceledAccountWaiter(t *testing.T) {
	gate := newResourceGate()
	account := uuid.New()
	release, err := gate.enter(t.Context(), account)
	require.NoError(t, err)
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		leave, err := gate.enter(ctx, account)
		if leave != nil {
			leave()
		}
		done <- err
	}()
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.turns[account].users == 2
	}, time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	gate.mu.Lock()
	users := gate.turns[account].users
	gate.mu.Unlock()
	require.Equal(t, 1, users)
	other, err := gate.enter(t.Context(), uuid.New())
	require.NoError(t, err, "a busy account must not block other accounts")
	other()
}
