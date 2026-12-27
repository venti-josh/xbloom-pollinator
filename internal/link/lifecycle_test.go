package link

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// session is a Session whose teardown the test can hold up.
type session struct {
	stream  *Stream
	release chan struct{} // Close returns when this is closed
	closing chan struct{} // closed when Close has been called
	done    atomic.Bool   // Close has returned
	dead    atomic.Bool
	once    sync.Once
	lost    chan func()
	entered int64        // when its Connect entered the Lifecycle, in the race test
	fails   atomic.Int32 // how many more calls to Close fail
	closes  atomic.Int32
}

func newTestSession() *session {
	return &session{stream: NewStream(1), release: make(chan struct{}), closing: make(chan struct{}), lost: make(chan func(), 1)}
}

func (s *session) Stream() *Stream   { return s.stream }
func (s *session) Alive() bool       { return !s.dead.Load() }
func (s *session) Watch(lost func()) { s.lost <- lost }
func (s *session) Close() error {
	s.once.Do(func() { close(s.closing) })
	<-s.release
	s.closes.Add(1)
	if s.fails.Add(-1) >= 0 {
		return errStillThere
	}
	s.done.Store(true)
	return nil
}

var errStillThere = errors.New("still connected")

func giving(s Session) func(context.Context) (Session, error) {
	return func(context.Context) (Session, error) { return s, nil }
}

// pending reports that c has not been closed or sent to yet.
func pending[T any](c <-chan T) bool {
	select {
	case <-c:
		return false
	case <-time.After(30 * time.Millisecond):
		return true
	}
}

func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func connected(t *testing.T, l *Lifecycle) *session {
	t.Helper()
	s := newTestSession()
	if err := l.Connect(context.Background(), giving(s)); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNoConnectBeginsUntilTheOldTeardownIsDone(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	notifications := l.Notifications()
	within(t, old.lost, "the watcher")() // the link drops
	within(t, old.closing, "teardown")
	if l.Current() != nil {
		t.Error("a lost session is still current")
	}

	began := make(chan struct{})
	result := make(chan error, 1)
	next := newTestSession()
	go func() {
		result <- l.Connect(context.Background(), func(context.Context) (Session, error) {
			if !old.done.Load() {
				t.Error("attempt began during the old teardown")
			}
			close(began)
			return next, nil
		})
	}()
	if !pending(began) {
		t.Fatal("attempt began during the old teardown")
	}
	if !pending(notifications) {
		t.Fatal("the stream closed before the teardown was done")
	}
	close(old.release)
	if err := within(t, result, "Connect"); err != nil {
		t.Fatal(err)
	}
	if _, open := <-notifications; open {
		t.Error("the old stream is still open")
	}
	if l.Current() != next {
		t.Error("the new session is not current")
	}
}

func TestConnectGivesUpWaitingWithItsContext(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	within(t, old.lost, "the watcher")()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := l.Connect(ctx, func(context.Context) (Session, error) {
		t.Error("attempt began during the old teardown")
		return nil, errors.New("no")
	})
	if !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want ErrBusy and the deadline", err)
	}
	close(old.release)
}

func TestDisconnectWaitsForAnAbandonedAttempt(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	late := newTestSession()
	finish := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	err := l.Connect(ctx, func(context.Context) (Session, error) {
		cancel()
		<-finish // a library call that takes no context
		return late, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v", err)
	}
	result := make(chan error, 1)
	go func() { result <- l.Disconnect() }()
	if !pending(result) {
		t.Fatal("Disconnect returned while the attempt was still running")
	}
	close(finish)
	within(t, late.closing, "the late session to be closed")
	if !pending(result) {
		t.Fatal("Disconnect returned before the late session was closed")
	}
	close(late.release)
	if err := within(t, result, "Disconnect"); err != nil {
		t.Fatal(err)
	}
	if l.Current() != nil {
		t.Error("the abandoned session became current")
	}
}

func TestDisconnectStopsAtItsBoundWhenTeardownHangs(t *testing.T) {
	l := NewLifecycle(50*time.Millisecond, 10*time.Millisecond)
	s := connected(t, l)
	notifications := l.Notifications()
	result := make(chan error, 1)
	go func() { result <- l.Disconnect() }()
	if err := within(t, result, "Disconnect"); !errors.Is(err, ErrTeardownTimeout) {
		t.Errorf("Disconnect = %v, want ErrTeardownTimeout", err)
	}
	// The reader is still told that the connection is over.
	within(t, notifications, "the stream to close")
	close(s.release)
}

func TestDisconnectDuringALiveConnect(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	s := newTestSession()
	close(s.release)
	began, finish := make(chan struct{}), make(chan struct{})
	connect := make(chan error, 1)
	go func() {
		connect <- l.Connect(context.Background(), func(context.Context) (Session, error) {
			close(began)
			<-finish
			return s, nil
		})
	}()
	within(t, began, "the attempt")
	disconnect := make(chan error, 1)
	go func() { disconnect <- l.Disconnect() }()
	if !pending(disconnect) {
		t.Fatal("Disconnect returned during the attempt")
	}
	close(finish)
	if err := within(t, connect, "Connect"); err == nil {
		t.Error("Connect succeeded although Disconnect was called")
	}
	if err := within(t, disconnect, "Disconnect"); err != nil {
		t.Fatal(err)
	}
	if !s.done.Load() || l.Current() != nil {
		t.Error("left connected")
	}
}

func TestConnectReplacesASessionThatHasGone(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	close(old.release)
	old.dead.Store(true) // the watcher has not noticed yet
	next := newTestSession()
	if err := l.Connect(context.Background(), giving(next)); err != nil {
		t.Fatal(err)
	}
	if l.Current() != next || !old.done.Load() {
		t.Error("Connect kept a connection that had dropped")
	}
}

func TestConnectKeepsALiveSession(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	s := connected(t, l)
	if err := l.Connect(context.Background(), func(context.Context) (Session, error) {
		t.Error("a second attempt")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	close(s.release)
}

func TestConnectKeepsTheAttemptsErrorWhenTimeRunsOut(t *testing.T) {
	l := NewLifecycle(5*time.Second, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := l.Connect(ctx, func(ctx context.Context) (Session, error) {
		<-ctx.Done()
		return nil, fmt.Errorf("%w: %w", ErrNotFound, ctx.Err())
	})
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want not found and the deadline", err)
	}
}

func TestUnstick(t *testing.T) {
	stuck := make(chan struct{})
	got, err := Unstick(func() (int, error) {
		<-stuck
		return 7, nil
	}, 10*time.Millisecond, func() { close(stuck) })
	if got != 7 || err != nil {
		t.Fatalf("Unstick = %d, %v", got, err)
	}
	if got, _ := Unstick(func() (int, error) { return 3, nil }, time.Hour, func() { t.Error("unstuck a call that returned") }); got != 3 {
		t.Fatal(got)
	}
	if got, _ := Unstick(func() (int, error) { return 4, nil }, time.Nanosecond, nil); got != 4 {
		t.Fatal(got)
	}
}

// A Connect that is waiting for a teardown when Disconnect is called must not
// connect afterwards.
func TestDisconnectStopsAConnectThatIsWaiting(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	within(t, old.lost, "the watcher")()

	connect := make(chan error, 1)
	go func() {
		connect <- l.Connect(context.Background(), func(context.Context) (Session, error) {
			t.Error("attempt began although Disconnect was called")
			s := newTestSession()
			close(s.release)
			return s, nil
		})
	}()
	if !pending(connect) {
		t.Fatal("Connect did not wait for the teardown")
	}
	disconnect := make(chan error, 1)
	go func() { disconnect <- l.Disconnect() }()
	if !pending(disconnect) {
		t.Fatal("Disconnect did not wait for the teardown")
	}
	close(old.release)
	if err := within(t, disconnect, "Disconnect"); err != nil {
		t.Fatal(err)
	}
	if err := within(t, connect, "Connect"); !errors.Is(err, ErrDisconnected) {
		t.Errorf("Connect = %v, want ErrDisconnected", err)
	}
	if l.Current() != nil {
		t.Error("Disconnect returned nil and there is a session")
	}
}

func TestConnectArrivingDuringDisconnect(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	disconnect := make(chan error, 1)
	go func() { disconnect <- l.Disconnect() }()
	within(t, old.closing, "teardown")

	connect := make(chan error, 1)
	go func() {
		connect <- l.Connect(context.Background(), func(context.Context) (Session, error) {
			t.Error("attempt began during a Disconnect")
			s := newTestSession()
			close(s.release)
			return s, nil
		})
	}()
	if err := within(t, connect, "Connect to be refused"); !errors.Is(err, ErrDisconnected) {
		t.Errorf("Connect = %v, want ErrDisconnected", err)
	}
	close(old.release)
	if err := within(t, disconnect, "Disconnect"); err != nil {
		t.Fatal(err)
	}
	if l.Current() != nil {
		t.Error("Disconnect returned nil and there is a session")
	}
	// A Connect called after it returned works.
	if s := connected(t, l); l.Current() != s {
		t.Error("cannot connect again")
	} else {
		close(s.release)
	}
}

type enteredKey struct{}

// Run with -race: drops, slow teardowns, connects and disconnects at once.
// After Disconnect returns nil, the only session there may be is one from a
// Connect that arrived after it had finished.
func TestLifecycleRaces(t *testing.T) {
	l := NewLifecycle(5*time.Second, time.Millisecond)
	var clock atomic.Int64
	// Stamps each Connect at the moment it enters, under the Lifecycle's lock.
	l.entered = func(ctx context.Context) {
		if at, ok := ctx.Value(enteredKey{}).(*atomic.Int64); ok {
			at.Store(clock.Add(1))
		}
	}
	var returned int64 // when the last Disconnect stopped refusing connects
	l.left = func() { returned = clock.Add(1) }
	connect := func() {
		var at atomic.Int64
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), enteredKey{}, &at), time.Second)
		defer cancel()
		l.Connect(ctx, func(context.Context) (Session, error) {
			s := newTestSession()
			s.entered = at.Load()
			time.AfterFunc(100*time.Microsecond, func() { close(s.release) }) // a slow teardown
			return s, nil
		})
	}
	drop := func() {
		if s, ok := l.Current().(*session); ok {
			select {
			case lost := <-s.lost:
				lost()
			default:
			}
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for _, work := range []func(){connect, connect, connect, drop} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					work()
					l.Notifications()
					time.Sleep(20 * time.Microsecond)
				}
			}
		}()
	}
	for range 500 {
		time.Sleep(200 * time.Microsecond)
		if err := l.Disconnect(); err != nil {
			t.Errorf("Disconnect = %v", err)
			break
		}
		if s, ok := l.Current().(*session); ok && s.entered < returned {
			t.Errorf("Disconnect returned nil with a session from an earlier Connect")
			break
		}
	}
	close(stop)
	wg.Wait()
}

func TestDisconnectTriesAgainAfterAFailedClose(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	s := connected(t, l)
	s.fails.Store(2)
	close(s.release)
	for i := range 2 {
		if err := l.Disconnect(); !errors.Is(err, errStillThere) {
			t.Fatalf("Disconnect %d = %v, want the failure", i+1, err)
		}
	}
	if l.Current() != nil {
		t.Error("a session being given up is still current")
	}
	if err := l.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if n := s.closes.Load(); n != 3 || !s.done.Load() {
		t.Errorf("closed %d times, done %v", n, s.done.Load())
	}
	if err := l.Disconnect(); err != nil || s.closes.Load() != 3 {
		t.Errorf("Disconnect with nothing left = %v after %d closes", err, s.closes.Load())
	}
}

func TestACloseThatFailsAfterTheBoundIsNotForgotten(t *testing.T) {
	l := NewLifecycle(20*time.Millisecond, 10*time.Millisecond)
	s := connected(t, l)
	s.fails.Store(1)
	if err := l.Disconnect(); !errors.Is(err, ErrTeardownTimeout) {
		t.Fatalf("Disconnect = %v, want ErrTeardownTimeout", err)
	}
	close(s.release)
	if err := l.Disconnect(); err == nil && !s.done.Load() {
		t.Fatal("Disconnect returned nil with the session still there")
	}
	if err := l.Disconnect(); err != nil || !s.done.Load() {
		t.Errorf("Disconnect = %v, done %v", err, s.done.Load())
	}
}

func TestNoDisconnectSucceedsWhileTheCloseFails(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	s := connected(t, l)
	s.fails.Store(1000)
	result := make(chan error, 2)
	go func() { result <- l.Disconnect() }()
	within(t, s.closing, "teardown")
	go func() { result <- l.Disconnect() }()
	if !pending(result) {
		t.Fatal("Disconnect did not wait")
	}
	close(s.release)
	for range 2 {
		if err := within(t, result, "Disconnect"); !errors.Is(err, errStillThere) {
			t.Errorf("Disconnect = %v, want the failure", err)
		}
	}
}

func TestConnectFirstClosesWhatIsLeft(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	old := connected(t, l)
	old.fails.Store(2)
	close(old.release)
	l.Disconnect()
	attempt := func(context.Context) (Session, error) {
		if !old.done.Load() {
			t.Error("attempt began with the old connection still there")
		}
		return newTestSession(), nil
	}
	if err := l.Connect(context.Background(), attempt); !errors.Is(err, ErrBusy) || !errors.Is(err, errStillThere) {
		t.Fatalf("Connect = %v, want ErrBusy and the failure", err)
	}
	if err := l.Connect(context.Background(), attempt); err != nil {
		t.Fatal(err)
	}
}

// An attempt can fail and leave a connection behind.
func TestConnectTearsDownWhatAFailedAttemptLeaves(t *testing.T) {
	l := NewLifecycle(5*time.Second, 10*time.Millisecond)
	s := newTestSession()
	s.fails.Store(1)
	close(s.release)
	failed := errors.New("no such service")
	err := l.Connect(context.Background(), func(context.Context) (Session, error) { return s, failed })
	if !errors.Is(err, failed) {
		t.Fatalf("Connect = %v", err)
	}
	for l.Disconnect() != nil {
	}
	if !s.done.Load() {
		t.Error("the connection was left open")
	}
}
