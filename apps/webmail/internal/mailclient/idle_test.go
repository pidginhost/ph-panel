package mailclient

import (
	"sync"
	"testing"
	"time"
)

func TestIdleBroker_Subscribe_ReceivesEvents(t *testing.T) {
	b := NewIdleBroker()
	ch, unsub := b.Subscribe(2)
	defer unsub()
	go b.Publish(IdleEvent{Folder: "INBOX", Counts: IdleCounts{Exists: 3}})
	select {
	case ev := <-ch:
		if ev.Folder != "INBOX" || ev.Counts.Exists != 3 {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for event")
	}
}

func TestIdleBroker_MultiSubscriberFanout(t *testing.T) {
	b := NewIdleBroker()
	const n = 5
	chans := make([]<-chan IdleEvent, 0, n)
	unsubs := make([]func(), 0, n)
	for i := 0; i < n; i++ {
		c, u := b.Subscribe(1)
		chans = append(chans, c)
		unsubs = append(unsubs, u)
	}
	defer func() {
		for _, u := range unsubs {
			u()
		}
	}()
	b.Publish(IdleEvent{Folder: "INBOX", Counts: IdleCounts{Exists: 7}})
	for i, c := range chans {
		select {
		case ev := <-c:
			if ev.Counts.Exists != 7 {
				t.Fatalf("sub %d wrong event: %+v", i, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("sub %d timeout", i)
		}
	}
}

func TestIdleBroker_DropOnFullBuffer(t *testing.T) {
	b := NewIdleBroker()
	_, _ = b.Subscribe(1)
	// Fill the buffer.
	b.Publish(IdleEvent{Folder: "INBOX"})
	// Next publish must not block and must increment the drop counter.
	done := make(chan struct{})
	go func() {
		b.Publish(IdleEvent{Folder: "Sent"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Publish blocked on full buffer")
	}
	if b.DroppedEvents() != 1 {
		t.Fatalf("expected 1 dropped, got %d", b.DroppedEvents())
	}
}

func TestIdleBroker_Unsubscribe_RemovesSubscriber(t *testing.T) {
	b := NewIdleBroker()
	c, unsub := b.Subscribe(1)
	unsub()
	// Channel must be closed.
	if _, ok := <-c; ok {
		t.Fatal("expected channel to be closed after Unsubscribe")
	}
	// Publish must not panic on no subscribers.
	b.Publish(IdleEvent{Folder: "INBOX"})
}

func TestIdleBroker_PublishUnsubscribeRaceSafe(t *testing.T) {
	for i := 0; i < 100; i++ {
		b := NewIdleBroker()
		c, unsub := b.Subscribe(1)
		b.Publish(IdleEvent{Folder: "INBOX"})
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.Publish(IdleEvent{Folder: "Sent"})
		}()
		unsub()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("Publish blocked during concurrent Unsubscribe")
		}
		requireIdleChannelClosed(t, c, "Unsubscribe")
	}
}

func TestIdleBroker_Close_ClosesAllSubscribers(t *testing.T) {
	b := NewIdleBroker()
	c1, _ := b.Subscribe(1)
	c2, _ := b.Subscribe(1)
	b.Close()
	for i, c := range []<-chan IdleEvent{c1, c2} {
		select {
		case _, ok := <-c:
			if ok {
				t.Fatalf("sub %d should be closed", i)
			}
		case <-time.After(time.Second):
			t.Fatalf("sub %d not closed within timeout", i)
		}
	}
	// Subscribe after close returns already-closed channel.
	c3, _ := b.Subscribe(1)
	if _, ok := <-c3; ok {
		t.Fatal("post-close Subscribe should return closed channel")
	}
}

func TestIdleBroker_ConcurrentPublishSafe(t *testing.T) {
	// Race detector + parallel publishers + parallel subscribers.
	b := NewIdleBroker()
	const subs = 4
	const events = 50
	var wg sync.WaitGroup
	for i := 0; i < subs; i++ {
		c, unsub := b.Subscribe(events)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer unsub()
			count := 0
			for range c {
				count++
				if count >= events {
					return
				}
			}
		}()
	}
	for i := 0; i < events; i++ {
		b.Publish(IdleEvent{Folder: "INBOX", Counts: IdleCounts{Exists: uint32(i)}})
	}
	b.Close()
	wg.Wait()
}

func TestMailClientIdle_LazyAllocates(t *testing.T) {
	mc := &MailClient{}
	b := mc.Idle()
	if b == nil {
		t.Fatal("Idle() returned nil broker")
	}
	if mc.Idle() != b {
		t.Fatal("Idle() should return the same broker on repeat calls")
	}
}

func TestMailClientClose_ClosesIdleBrokerSubscribers(t *testing.T) {
	mc := &MailClient{}
	ch, _ := mc.Idle().Subscribe(1)
	if err := mc.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("idle subscriber should be closed after MailClient.Close")
		}
	case <-time.After(time.Second):
		t.Fatal("idle subscriber did not close after MailClient.Close")
	}
}

func TestMailClientIdle_AfterCloseReturnsClosedBroker(t *testing.T) {
	mc := &MailClient{}
	if err := mc.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	ch, _ := mc.Idle().Subscribe(1)
	if _, ok := <-ch; ok {
		t.Fatal("Idle after Close should return a closed broker")
	}
}

func requireIdleChannelClosed(t *testing.T, ch <-chan IdleEvent, action string) {
	t.Helper()
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-time.After(time.Second):
			t.Fatalf("channel did not close after %s", action)
		}
	}
}
