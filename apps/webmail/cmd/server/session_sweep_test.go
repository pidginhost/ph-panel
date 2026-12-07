package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

type fakeSweepStore struct {
	live          map[uuid.UUID]struct{}
	liveErr       error
	asked         []uuid.UUID
	query         func()
	deleteErr     error
	deleteExpired func(context.Context) (int64, error)
	liveContext   context.Context
}

func (f *fakeSweepStore) DeleteExpired(ctx context.Context) (int64, error) {
	if f.deleteExpired != nil {
		return f.deleteExpired(ctx)
	}
	return 0, f.deleteErr
}

func (f *fakeSweepStore) LiveIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]struct{}, error) {
	f.liveContext = ctx
	f.asked = append(f.asked, ids...)
	if f.query != nil {
		f.query()
	}
	if f.liveErr != nil {
		return nil, f.liveErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := map[uuid.UUID]struct{}{}
	for _, id := range ids {
		if _, ok := f.live[id]; ok {
			out[id] = struct{}{}
		}
	}
	return out, nil
}

// subscribed returns a channel that closes when mc is closed.
func subscribed(t *testing.T, mc *mailclient.MailClient) <-chan mailclient.IdleEvent {
	t.Helper()
	events, _ := mc.Idle().Subscribe(1)
	return events
}

func isClosed(ch <-chan mailclient.IdleEvent) bool {
	select {
	case _, ok := <-ch:
		return !ok
	default:
		return false
	}
}

// TestSweepReleasesClientsOfEndedSessions covers sessions that expired
// or were deleted without a logout. Their pooled IMAP connection, and
// the push watcher bound to it, must go with them instead of living
// until the process restarts.
func TestSweepReleasesClientsOfEndedSessions(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	liveID, endedID := uuid.New(), uuid.New()
	liveClient, endedClient := &mailclient.MailClient{}, &mailclient.MailClient{}
	pool.Put(liveID, liveClient)
	pool.Put(endedID, endedClient)
	liveEvents, endedEvents := subscribed(t, liveClient), subscribed(t, endedClient)

	store := &fakeSweepStore{live: map[uuid.UUID]struct{}{liveID: {}}}
	sweep(context.Background(), store, pool)

	if _, ok := pool.Lookup(endedID); ok {
		t.Fatal("client of an ended session is still pooled")
	}
	if !isClosed(endedEvents) {
		t.Fatal("client of an ended session was not closed")
	}
	if mc, ok := pool.Lookup(liveID); !ok || mc != liveClient {
		t.Fatal("client of a live session was dropped")
	}
	if isClosed(liveEvents) {
		t.Fatal("client of a live session was closed")
	}
}

func TestSweepKeepsClientsWhenLivenessIsUnknown(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	id := uuid.New()
	mc := &mailclient.MailClient{}
	pool.Put(id, mc)
	events := subscribed(t, mc)

	sweep(context.Background(), &fakeSweepStore{liveErr: errors.New("db down")}, pool)

	if got, ok := pool.Lookup(id); !ok || got != mc || isClosed(events) {
		t.Fatal("a failed liveness query must not drop pooled clients")
	}
}

func TestSweepInvalidatesDialOfEndedSession(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	id := uuid.New()
	mc := &mailclient.MailClient{}
	events := subscribed(t, mc)
	started, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := pool.GetOrDial(context.Background(), id, func(context.Context) (*mailclient.MailClient, error) {
			close(started)
			<-release
			return mc, nil
		})
		finished <- err
	}()
	t.Cleanup(func() { close(release) })
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("dial did not start")
	}
	sweep(context.Background(), &fakeSweepStore{}, pool)
	release <- struct{}{}
	select {
	case err := <-finished:
		require.ErrorIs(t, err, wmhttp.ErrNoMailclient)
	case <-time.After(time.Second):
		t.Fatal("dial did not finish")
	}
	require.Empty(t, pool.SessionIDs())
	require.True(t, isClosed(events), "late dial result must be closed")
}

func TestSweepKeepsSessionAddedDuringLivenessQuery(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	endedID, newID := uuid.New(), uuid.New()
	pool.Put(endedID, &mailclient.MailClient{})
	mc := &mailclient.MailClient{}
	events := subscribed(t, mc)
	store := &fakeSweepStore{query: func() { pool.Put(newID, mc) }}
	sweep(context.Background(), store, pool)
	require.Equal(t, []uuid.UUID{endedID}, store.asked)
	require.Equal(t, []uuid.UUID{newID}, pool.SessionIDs())
	require.False(t, isClosed(events), "a session not queried must stay open")
}

func TestSweepReleasesClientsWhenRowDeletionFails(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	id := uuid.New()
	mc := &mailclient.MailClient{}
	pool.Put(id, mc)
	events := subscribed(t, mc)
	store := &fakeSweepStore{deleteErr: errors.New("row locked")}
	sweep(context.Background(), store, pool)
	require.Equal(t, []uuid.UUID{id}, store.asked)
	require.Empty(t, pool.SessionIDs())
	require.True(t, isClosed(events), "liveness alone is sufficient to close an ended session")
}

func TestSweepBoundsBlockedDeletionBeforeCheckingLiveness(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	mc := &mailclient.MailClient{}
	pool.Put(uuid.New(), mc)
	events := subscribed(t, mc)
	store := &fakeSweepStore{deleteExpired: func(ctx context.Context) (int64, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sweep(ctx, store, pool)
	require.NoError(t, ctx.Err(), "a locked row must not consume the parent's entire lifetime")
	require.NotNil(t, store.liveContext)
	_, bounded := store.liveContext.Deadline()
	require.True(t, bounded, "liveness queries also need a deadline")
	require.Empty(t, pool.SessionIDs(), "deletion timeout must not prevent liveness-based cleanup")
	require.True(t, isClosed(events))
}

func TestSweepBoundsLivenessQueryWithoutCallerDeadline(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	pool.Put(uuid.New(), &mailclient.MailClient{})
	store := &fakeSweepStore{}
	store.query = func() {
		_, bounded := store.liveContext.Deadline()
		require.True(t, bounded, "liveness must not rely on a caller deadline")
		require.NoError(t, store.liveContext.Err(), "deletion must not cancel the liveness query")
	}
	sweep(context.Background(), store, pool)
	require.ErrorIs(t, store.liveContext.Err(), context.Canceled, "release the query timer after use")
}

type fakePushPruner struct {
	mu      sync.Mutex
	cutoffs []time.Time
}

func (f *fakePushPruner) DeleteFailedOlderThan(_ context.Context, cutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cutoffs = append(f.cutoffs, cutoff)
	return 0, nil
}

// TestSessionSweeperPrunesFailedPushSubscriptions wires the failed push
// subscription cleanup into the sweeper tick. Rows the push service
// reported gone used to stay in the table forever.
func TestSessionSweeperPrunesFailedPushSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		pruner := &fakePushPruner{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			startSessionSweeper(ctx, &fakeSweepStore{}, wmhttp.NewMailclientPool(), pruner)
		}()

		synctest.Wait()
		pruner.mu.Lock()
		before := len(pruner.cutoffs)
		pruner.mu.Unlock()
		require.Zero(t, before, "pruned before the first tick")

		time.Sleep(sessionSweepInterval)
		synctest.Wait()
		pruner.mu.Lock()
		cutoffs := append([]time.Time(nil), pruner.cutoffs...)
		pruner.mu.Unlock()
		require.Len(t, cutoffs, 1, "one prune per sweeper tick")
		want := time.Now().Add(-failedPushSubscriptionRetention)
		require.Truef(t, cutoffs[0].Equal(want), "cutoff %v, want %v", cutoffs[0], want)

		cancel()
		<-done
	})
}
