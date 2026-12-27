package link

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Session is one established connection, as a Bluetooth implementation gives
// it to a Lifecycle.
type Session interface {
	// Stream carries the connection's notifications. The Lifecycle closes it.
	Stream() *Stream
	// Alive asks whether the connection is still up.
	Alive() bool
	// Watch calls lost if the connection goes, and returns once it has or once
	// Close has been called.
	Watch(lost func())
	// Close tears the connection down and returns when that is done, or with an
	// error if the connection may still be there. It is then called again.
	Close() error
}

// Lifecycle keeps the order of connecting and tearing down, so that the
// Bluetooth stack never works on two connections to the one machine at once:
// no attempt begins until the last one and its teardown are over, and
// Disconnect waits for both.
type Lifecycle struct {
	bound time.Duration // the longest to wait for a teardown
	grace time.Duration // for an attempt to report after its context ends

	mu          sync.Mutex
	current     Session
	stream      *Stream // of the latest session
	unclosed    Session // its Close failed, so it may still be connected
	unclosedErr error
	pending     int // attempts and teardowns running
	idle        chan struct{}
	asked       uint64 // how often Disconnect has been called
	leaving     int    // calls to Disconnect still running

	// For tests, both called with mu held: a Connect has arrived, and a
	// Disconnect has stopped refusing them.
	entered func(context.Context)
	left    func()
}

// NewLifecycle returns a Lifecycle with no connection.
func NewLifecycle(bound, grace time.Duration) *Lifecycle {
	return &Lifecycle{bound: bound, grace: grace}
}

// begin and end bracket an attempt or a teardown. Both need mu.
func (l *Lifecycle) begin() {
	if l.pending == 0 {
		l.idle = make(chan struct{})
	}
	l.pending++
}

func (l *Lifecycle) end() {
	l.pending--
	if l.pending == 0 {
		close(l.idle)
	}
}

// teardown closes s in the background. The caller holds mu. The stream is
// closed last, so that a reader learns of the end only once it is safe to
// reconnect, unless the teardown outlasts the bound. A session that fails to
// close is kept, for the next Connect or Disconnect to try again.
func (l *Lifecycle) teardown(s Session) {
	l.begin()
	go func() {
		closed := make(chan error, 1)
		go func() { closed <- s.Close() }()
		var err error
		select {
		case err = <-closed:
			s.Stream().Close()
		case <-time.After(l.bound):
			s.Stream().Close()
			err = <-closed
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if err != nil {
			l.unclosed, l.unclosedErr = s, err
		}
		l.end()
	}()
}

// retry closes again what failed to close, if nothing else is running. It needs
// mu.
func (l *Lifecycle) retry() {
	if s := l.unclosed; s != nil && l.pending == 0 {
		l.unclosed, l.unclosedErr = nil, nil
		l.teardown(s)
	}
}

// lost tears down s if it is still the connection.
func (l *Lifecycle) lost(s Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current == s {
		l.current = nil
		l.teardown(s)
	}
}

// Current returns the connection, or nil.
func (l *Lifecycle) Current() Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// Notifications is the channel of the latest connection; see Transport.
func (l *Lifecycle) Notifications() <-chan []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stream == nil {
		return Closed()
	}
	return l.stream.C()
}

// Connect makes a connection with attempt, unless there is a live one. It waits
// for what is still running, as long as ctx allows. An attempt that outlives
// ctx is left to finish and then torn down, and so is a session that attempt
// returns along with an error. If an earlier session failed to close, Connect
// tries that once more, and fails with ErrBusy if it is still there.
func (l *Lifecycle) Connect(ctx context.Context, attempt func(context.Context) (Session, error)) error {
	l.mu.Lock()
	if l.entered != nil {
		l.entered(ctx)
	}
	// Disconnect wins over every Connect that was called before it returned.
	asked, leaving := l.asked, l.leaving
	l.mu.Unlock()
	if leaving > 0 {
		return ErrDisconnected
	}
	retried := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s := l.Current(); s != nil {
			if s.Alive() {
				return nil
			}
			l.lost(s)
		}
		l.mu.Lock()
		if l.asked != asked {
			l.mu.Unlock()
			return ErrDisconnected
		}
		if l.current != nil {
			l.mu.Unlock()
			continue
		}
		if l.pending == 0 {
			if l.unclosed == nil {
				break // still locked
			}
			if retried {
				err := l.unclosedErr
				l.mu.Unlock()
				return fmt.Errorf("%w: %w", ErrBusy, err)
			}
			retried = true
			l.retry()
		}
		idle := l.idle
		l.mu.Unlock()
		select {
		case <-idle:
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrBusy, ctx.Err())
		}
	}
	l.begin()
	l.mu.Unlock()

	done := make(chan error, 1)
	abandoned := false // guarded by mu
	go func() {
		s, err := attempt(ctx)
		l.mu.Lock()
		defer l.mu.Unlock()
		defer l.end()
		switch {
		case err != nil:
			if s != nil {
				l.teardown(s)
			}
		case abandoned || ctx.Err() != nil || l.asked != asked:
			if err = ctx.Err(); err == nil {
				err = ErrDisconnected
			}
			l.teardown(s) // counted before this attempt ends
		default:
			l.current, l.stream = s, s.Stream()
			go s.Watch(func() { l.lost(s) })
		}
		done <- err
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	// Give the attempt a moment to say how far it got.
	select {
	case err := <-done:
		return err
	case <-time.After(l.grace):
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case err := <-done:
		return err
	default:
		abandoned = true
		return ctx.Err()
	}
}

// Disconnect tears down the connection and waits, up to the bound, for that and
// for any attempt still running. An attempt that succeeds meanwhile is undone,
// and a Connect that is waiting, or arrives before Disconnect returns, fails.
// So after a nil return there is no connection until Connect is called again.
// It fails if the session's Close does; calling it again tries that again.
func (l *Lifecycle) Disconnect() error {
	bound := time.After(l.bound)
	l.mu.Lock()
	l.asked++
	l.leaving++
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.leaving--
		if l.left != nil {
			l.left()
		}
	}()
	if s := l.current; s != nil {
		l.current = nil
		l.teardown(s)
	} else {
		l.retry()
	}
	for l.pending > 0 {
		idle := l.idle
		l.mu.Unlock()
		select {
		case <-idle:
		case <-bound:
			return ErrTeardownTimeout
		}
		l.mu.Lock()
	}
	defer l.mu.Unlock()
	return l.unclosedErr
}

// Unstick runs call. If it has not returned after d, it runs unstick, which
// should make it return, and goes on waiting. With no unstick it only waits.
func Unstick[T any](call func() (T, error), d time.Duration, unstick func()) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := call()
		done <- result{v, err}
	}()
	if unstick != nil {
		select {
		case r := <-done:
			return r.v, r.err
		case <-time.After(d):
			unstick()
		}
	}
	r := <-done
	return r.v, r.err
}
