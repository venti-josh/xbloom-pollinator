package link

import "time"

// Clock tells the time, so that tests can control it.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is a time.Timer that a Clock can stand in for.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// SystemClock is the real clock.
func SystemClock() Clock { return systemClock{} }

type systemClock struct{}

func (systemClock) Now() time.Time                 { return time.Now() }
func (systemClock) NewTimer(d time.Duration) Timer { return systemTimer{time.NewTimer(d)} }

type systemTimer struct{ t *time.Timer }

func (t systemTimer) C() <-chan time.Time { return t.t.C }
func (t systemTimer) Stop() bool          { return t.t.Stop() }

// alarm is a timer that can be off, for use in a select.
type alarm struct {
	clock Clock
	timer Timer // nil when off
}

func (a *alarm) set(d time.Duration) {
	a.stop()
	a.timer = a.clock.NewTimer(d)
}

// stop also acknowledges an alarm that has gone off.
func (a *alarm) stop() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

func (a *alarm) on() bool { return a.timer != nil }

// C never delivers when the alarm is off.
func (a *alarm) C() <-chan time.Time {
	if a.timer == nil {
		return nil
	}
	return a.timer.C()
}
