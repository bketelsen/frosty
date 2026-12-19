package events

import (
	"testing"
	"time"
)

func TestNotifyCoalesces(t *testing.T) {
	b := NewBroadcaster()
	ch, cancel := b.Subscribe()
	defer cancel()
	b.Notify()
	b.Notify()
	if len(ch) != 1 {
		t.Fatalf("got %d pending signals, want 1", len(ch))
	}
}

func TestCancelRemovesSubscriber(t *testing.T) {
	b := NewBroadcaster()
	_, cancel := b.Subscribe()
	if b.Len() != 1 {
		t.Fatal("missing subscriber")
	}
	cancel()
	cancel()
	if b.Len() != 0 {
		t.Fatal("subscriber still registered")
	}
}

func TestNotifyNeverBlocks(t *testing.T) {
	b := NewBroadcaster()
	_, cancel := b.Subscribe()
	defer cancel()
	done := make(chan struct{})
	go func() {
		for range 100 {
			b.Notify()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Notify blocked")
	}
}
