package fakemachine

import (
	"sync"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

// Clock is a link.Clock that moves only when told to.
type Clock struct {
	settle func()

	mu     sync.Mutex
	now    time.Time
	timers map[*timer]struct{}
}

// NewClock returns a clock standing at now. Advance calls settle before it
// looks for the next timer and after each one goes off, so that the code under
// test can react and set its next timer in time: pass synctest.Wait, inside a
// synctest bubble. It may be nil if nothing under test runs in a goroutine.
func NewClock(now time.Time, settle func()) *Clock {
	if settle == nil {
		settle = func() {}
	}
	return &Clock{settle: settle, now: now, timers: map[*timer]struct{}{}}
}

// Now implements link.Clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer implements link.Clock.
func (c *Clock) NewTimer(d time.Duration) link.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{clock: c, at: c.now.Add(d), c: make(chan time.Time, 1)}
	if d <= 0 {
		t.c <- c.now
	} else {
		c.timers[t] = struct{}{}
	}
	return t
}

// Advance moves the clock on by d, letting each timer on the way go off at its
// own time.
func (c *Clock) Advance(d time.Duration) {
	target := c.Now().Add(d)
	for {
		c.settle()
		if !c.fire(target) {
			return
		}
	}
}

// fire sets off the earliest timer up to target. If there is none it moves the
// clock to target and reports false.
func (c *Clock) fire(target time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	var next *timer
	for t := range c.timers {
		if !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
			next = t
		}
	}
	if next == nil {
		c.now = target
		return false
	}
	c.now = next.at
	delete(c.timers, next)
	next.c <- c.now
	return true
}

type timer struct {
	clock *Clock
	at    time.Time
	c     chan time.Time
}

func (t *timer) C() <-chan time.Time { return t.c }

func (t *timer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	_, running := t.clock.timers[t]
	delete(t.clock.timers, t)
	return running
}
