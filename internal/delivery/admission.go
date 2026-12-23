package delivery

import (
	"context"
	"sync"
)

// admissionLock is a mutex built on a one-slot channel. The scheduler holds it
// while it writes to the store, and a write can wait in SQLite's busy handler,
// which sleeps on a timer. Waiting on a channel is durable blocking in
// testing/synctest, so a bubble's clock still advances and the holder wakes;
// waiting on a sync.Mutex is not, and freezes the bubble. In production the two
// behave the same. The zero value is unlocked.
type admissionLock struct {
	once sync.Once
	ch   chan struct{}
}

func (l *admissionLock) slot() chan struct{} {
	l.once.Do(func() { l.ch = make(chan struct{}, 1) })
	return l.ch
}

func (l *admissionLock) Lock() { l.slot() <- struct{}{} }

func (l *admissionLock) Unlock() {
	select {
	case <-l.slot():
	default:
		panic("delivery: unlock of unlocked admission lock")
	}
}

// LockContext takes the lock unless ctx ends first, so a reader never waits
// on admission indefinitely.
func (l *admissionLock) LockContext(ctx context.Context) error {
	select {
	case l.slot() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
