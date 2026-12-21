package delivery

import (
	"testing"
	"testing/synctest"
	"time"
)

// The scheduler holds admission while it writes to the store, and a write can
// wait in SQLite's busy handler, which sleeps on a timer. Another goroutine
// waiting for admission must not stop that timer from firing. Under synctest a
// goroutine waiting on a sync.Mutex freezes the bubble's clock, so the holder
// would never wake.
func TestWaitingForAdmissionLetsTimeAdvance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l admissionLock
		l.Lock()
		acquired := make(chan struct{})
		go func() {
			l.Lock()
			close(acquired)
			l.Unlock()
		}()
		synctest.Wait()
		time.Sleep(time.Millisecond) // the holder's busy wait
		l.Unlock()
		<-acquired
	})
}

func TestUnlockingAnUnlockedAdmissionPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Unlock of an unlocked admission lock did not panic")
		}
	}()
	var l admissionLock
	l.Unlock()
}

// A sync.Mutex here would fail the first test: compile-time proof that the
// type under test is the one the Scheduler uses.
var _ = func(s *Scheduler) *admissionLock { return &s.admission }
