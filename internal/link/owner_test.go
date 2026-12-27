package link_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

var start = time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)

// hooks lets a test stand between the owner and the fake machine.
type hooks struct {
	*fakemachine.Machine
	connect    func(context.Context) error
	write      func(context.Context, []byte) error
	disconnect func() error
}

func (h *hooks) Connect(ctx context.Context) error {
	if h.connect != nil {
		return h.connect(ctx)
	}
	return h.Machine.Connect(ctx)
}

func (h *hooks) Write(ctx context.Context, b []byte) error {
	if h.write != nil {
		return h.write(ctx, b)
	}
	return h.Machine.Write(ctx, b)
}

func (h *hooks) Disconnect() error {
	if h.disconnect != nil {
		return h.disconnect()
	}
	return h.Machine.Disconnect()
}

type rig struct {
	*testing.T
	clock *fakemachine.Clock
	m     *fakemachine.Machine
	hooks *hooks
	o     *link.Owner
	stop  func() // ends Run and waits for it
	ended chan struct{}
	err   error // what Run returned, once it has ended
	rush  bool  // the clock does not wait for the owner to react
}

// owner runs test in a synctest bubble, which fails if a goroutine outlives
// Run. Nothing has happened yet when test is called: Run starts with r.run.
func owner(t *testing.T, test func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := &rig{T: t, stop: func() {}}
		r.clock = fakemachine.NewClock(start, func() {
			if !r.rush {
				synctest.Wait()
			}
		})
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.hooks = &hooks{Machine: r.m}
		r.o = link.NewOwner(r.hooks, r.clock)
		test(r)
		r.stop()
	})
}

func (r *rig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	r.ended = make(chan struct{})
	go func() { r.err = r.o.Run(ctx); close(r.ended) }()
	r.stop = func() { cancel(); <-r.ended }
	synctest.Wait()
}

// connected runs the owner until it is connected.
func (r *rig) connected() {
	r.Helper()
	r.run()
	r.clock.Advance(3 * time.Second)
	r.wantLink(link.Connected)
}

func (r *rig) wantLink(want link.LinkState) {
	r.Helper()
	synctest.Wait()
	if got := r.o.Status(); got.Link != want {
		r.Fatalf("link = %v (note %q), want %v", got.Link, got.Note, want)
	}
}

type call struct {
	t     *testing.T
	event protocol.Event
	err   error
	done  chan struct{}
}

func (r *rig) send(ctx context.Context, steps []protocol.Step, wait func(protocol.Event) bool, timeout time.Duration) *call {
	c := &call{t: r.T, done: make(chan struct{})}
	go func() {
		c.event, c.err = r.o.Send(ctx, steps, wait, timeout)
		close(c.done)
	}()
	synctest.Wait()
	return c
}

func (c *call) running() bool {
	synctest.Wait()
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *call) want(err error) {
	c.t.Helper()
	if c.running() {
		c.t.Fatal("Send has not returned")
	}
	if !errors.Is(c.err, err) {
		c.t.Fatalf("Send = %v, want %v", c.err, err)
	}
}

func state(want ...protocol.State) func(protocol.Event) bool {
	return func(e protocol.Event) bool {
		return e.Kind == protocol.KindState && slices.Contains(want, e.State)
	}
}

func steps(frames ...[]byte) []protocol.Step {
	var s []protocol.Step
	for _, f := range frames {
		s = append(s, protocol.Step{Frame: f})
	}
	return s
}

func example() recipe.Recipe {
	return recipe.Recipe{
		Name: "Example", DoseG: 15, Grind: 60, RPM: 120,
		Pours: []recipe.Pour{
			{VolumeML: 120, TempC: 92, Pattern: recipe.Spiral, PauseS: 45, FlowRate: 3},
			{VolumeML: 120, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3},
		},
	}
}

func (r *rig) loadSteps() []protocol.Step {
	r.Helper()
	s, err := protocol.LoadSteps(example())
	if err != nil {
		r.Fatal(err)
	}
	return s
}

func (r *rig) armed() {
	r.Helper()
	c := r.send(context.Background(), r.loadSteps(), state(protocol.Armed), protocol.ArmTimeout)
	r.clock.Advance(5 * time.Second)
	c.want(nil)
}

func (r *rig) count(frame []byte) int {
	n := 0
	for _, f := range r.m.Frames() {
		if bytes.Equal(f.Frame, frame) {
			n++
		}
	}
	return n
}

func (r *rig) wantFrames(want int, when string) {
	r.Helper()
	synctest.Wait()
	if got := len(r.m.Frames()); got != want {
		r.Errorf("%d frames received %s, want %d", got, when, want)
	}
}

const handshake = 2 // frames the owner sends on a new connection

func TestConnectedAfterTheHandshake(t *testing.T) {
	owner(t, func(r *rig) {
		if s := r.o.Status(); s.Link != link.Connecting || !s.Since.Equal(start) {
			t.Errorf("before Run: %+v", s)
		}
		r.run()
		r.clock.Advance(2400 * time.Millisecond)
		r.wantLink(link.Connecting) // the machine still needs a moment
		if _, err := r.o.Send(context.Background(), steps(protocol.Cancel()), nil, 0); !errors.Is(err, link.ErrNotConnected) {
			t.Errorf("Send during the handshake = %v", err)
		}
		r.clock.Advance(100 * time.Millisecond)
		r.wantLink(link.Connected)
		s := r.o.Status()
		if s.Machine.State != protocol.Idle || s.Machine.Raw != 1 || s.Machine.Firmware != "V12.0D.500" {
			t.Errorf("machine = %+v", s.Machine)
		}
		if !s.Since.Equal(start.Add(2500 * time.Millisecond)) {
			t.Errorf("since = %v", s.Since)
		}
		f := r.m.Frames()
		if len(f) != handshake || !bytes.Equal(f[0].Frame, protocol.SessionStart()) || !bytes.Equal(f[1].Frame, protocol.StatusQuery()) {
			t.Fatalf("frames = %x", f)
		}
		if gap := f[1].At.Sub(f[0].At); gap != 500*time.Millisecond {
			t.Errorf("gap = %v, want 500ms", gap)
		}
	})
}

func TestNoNotificationIsNotConnected(t *testing.T) {
	owner(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		var disconnects int
		r.hooks.disconnect = func() error { disconnects++; return r.m.Disconnect() }
		r.run()
		r.clock.Advance(10 * time.Second)
		r.wantLink(link.Connecting)
		r.clock.Advance(time.Second)
		r.wantLink(link.MachineOff)
		if disconnects != 1 {
			t.Errorf("%d disconnects, want 1", disconnects)
		}
		r.clock.Advance(time.Minute)
		if n := len(r.m.Attempts()); n < 3 {
			t.Errorf("%d attempts, want it to keep trying", n)
		}
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = false })
		r.clock.Advance(2 * time.Minute)
		r.wantLink(link.Connected)
	})
}

func TestNoStateReportIsUnknown(t *testing.T) {
	owner(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport, b.ShortAck = true, true })
		r.connected()
		if s := r.o.Status().Machine.State; s != protocol.Unknown {
			t.Errorf("state = %v, want Unknown", s)
		}
	})
}

func TestOffAtBootRetriesForever(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	owner(t, func(r *rig) {
		r.m.PowerOff()
		r.run()
		r.wantLink(link.Connecting) // the first attempt is still looking
		r.clock.Advance(3 * 24 * time.Hour)
		r.wantLink(link.MachineOff)
		attempts := r.m.Attempts()
		if len(attempts) < 1000 {
			t.Fatalf("%d attempts in three days", len(attempts))
		}
		want := time.Second
		for i := 1; i < len(attempts); i++ {
			if gap := attempts[i].Began.Sub(attempts[i-1].Ended); gap != want {
				t.Fatalf("gap %d = %v, want %v", i, gap, want)
			}
			want = min(2*want, time.Minute)
		}
		if since := r.o.Status().Since; !since.Equal(attempts[0].Ended) {
			t.Errorf("since = %v, want the end of the first attempt", since)
		}
		r.wantFrames(0, "with the machine off")
		if n := strings.Count(logged.String(), "\n"); n > 3 {
			t.Errorf("%d log lines in three days:\n%s", n, logged.String())
		}
		r.m.PowerOn()
		r.clock.Advance(time.Minute + 3*time.Second)
		r.wantLink(link.Connected)
	})
}

func TestLogAndErrorsHideTheAddress(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	// Not a real address.
	secrets := []string{"00:00:5E:00:53:01", "00_00_5E_00_53_01", "00005E00-5301-0000-0000-000000000000"}
	leak := errors.New("no object " + strings.Join(secrets, " "))
	owner(t, func(r *rig) {
		r.hooks.connect = func(context.Context) error { return leak }
		r.run()
		r.wantLink(link.MachineOff)
		r.hooks.connect = nil
		r.clock.Advance(4 * time.Second)
		r.wantLink(link.Connected)
		r.hooks.write = func(context.Context, []byte) error { return leak }
		c := r.send(context.Background(), steps(protocol.Cancel()), nil, 0)
		c.want(leak)
		r.hooks.write = nil
		for _, s := range secrets {
			if strings.Contains(c.err.Error(), s) || strings.Contains(logged.String(), s) {
				t.Errorf("%s got out:\n%v\n%s", s, c.err, logged.String())
			}
		}
		if !strings.Contains(logged.String(), "no object") {
			t.Errorf("the reason was not logged:\n%s", logged.String())
		}
	})
}

func TestSendLoadsWithItsWaits(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		load := r.loadSteps()
		began := r.clock.Now()
		c := r.send(context.Background(), load, state(protocol.Armed), protocol.ArmTimeout)
		r.clock.Advance(10 * time.Second)
		c.want(nil)
		if c.event.State != protocol.Armed || c.event.Raw != 0x1F {
			t.Errorf("event = %+v", c.event)
		}
		at := began
		for i, f := range r.m.Frames()[handshake:] {
			if !bytes.Equal(f.Frame, load[i].Frame) || !f.At.Equal(at) {
				t.Errorf("frame %d at %v, want %v", i, f.At.Sub(began), at.Sub(began))
			}
			at = at.Add(load[i].Wait)
		}
		if r.m.Starts() != 0 {
			t.Error("a brew began")
		}
	})
}

func TestSendWithoutAWaitReturnsAfterTheLastPause(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		c := r.send(context.Background(), []protocol.Step{{Frame: protocol.SessionStart(), Wait: time.Second}}, nil, 0)
		r.clock.Advance(999 * time.Millisecond)
		if !c.running() {
			t.Fatal("returned before the wait was over")
		}
		r.clock.Advance(time.Millisecond)
		c.want(nil)
	})
}

func TestSendIgnoresWhatCameBefore(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		for range 50 {
			// The owner may not have read these when the call begins.
			r.m.SetState(0x1D)
			r.m.SetState(0x1F)
			c := r.send(context.Background(), steps(protocol.SessionStart()), state(protocol.Armed), time.Second)
			if !c.running() {
				t.Fatal("an old event counted")
			}
			r.m.SetState(0x1F)
			c.want(nil)
		}
	})
}

// An event that comes between two frames counts, and the frames after it are
// still written.
func TestSendFinishesItsFramesAfterTheEvent(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		c := r.send(context.Background(), []protocol.Step{
			{Frame: protocol.SessionStart(), Wait: time.Second},
			{Frame: protocol.SessionStart()},
		}, state(protocol.PresetsSaved), time.Second)
		r.m.SetState(0x25)
		r.m.SetState(0x01)
		if !c.running() {
			t.Fatal("returned with a frame left")
		}
		r.clock.Advance(time.Second)
		c.want(nil)
		r.wantFrames(handshake+2, "in all")
	})
}

func TestSendTimeout(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		c := r.send(context.Background(), []protocol.Step{
			{Frame: protocol.SessionStart(), Wait: 5 * time.Second},
			{Frame: protocol.SessionStart()},
		}, state(protocol.Armed), 2*time.Second)
		r.clock.Advance(6999 * time.Millisecond) // it starts at the last frame
		if !c.running() {
			t.Fatal("timed out early")
		}
		r.clock.Advance(time.Millisecond)
		c.want(link.ErrTimeout)
		r.clock.Advance(time.Hour)
		r.wantFrames(handshake+2, "after the timeout")
		r.wantLink(link.Connected)
	})
}

func TestSendOneAtATime(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		a := r.send(context.Background(), []protocol.Step{
			{Frame: protocol.SessionStart(), Wait: time.Second}, {Frame: protocol.SessionStart()},
		}, nil, 0)
		b := r.send(context.Background(), steps(protocol.Cancel()), nil, 0)
		r.wantFrames(handshake+1, "while the first Send waits")
		// A Send that gives up in the queue is never written.
		ctx, cancel := context.WithCancel(context.Background())
		c := r.send(ctx, steps(protocol.Commit()), nil, 0)
		cancel()
		c.want(context.Canceled)
		r.clock.Advance(time.Second)
		a.want(nil)
		b.want(nil)
		f := r.m.Frames()
		if len(f) != handshake+3 || !bytes.Equal(f[len(f)-1].Frame, protocol.Cancel()) {
			t.Errorf("frames = %x", f)
		}
	})
}

func TestCancelBetweenTwoFrames(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		ctx, cancel := context.WithCancel(context.Background())
		c := r.send(ctx, []protocol.Step{
			{Frame: protocol.SessionStart(), Wait: time.Second}, {Frame: protocol.Commit()},
		}, state(protocol.Brewing), time.Second)
		r.clock.Advance(500 * time.Millisecond)
		cancel()
		c.want(context.Canceled) // with no time passing
		next := r.send(context.Background(), steps(protocol.Cancel()), nil, 0)
		next.want(nil) // straight away
		r.clock.Advance(time.Hour)
		if r.count(protocol.Commit()) != 0 {
			t.Error("a frame was written after Send returned")
		}
	})
}

// The wait between frames ending at the moment ctx does must not let a frame
// through.
func TestCancelAtTheMomentOfTheNextFrame(t *testing.T) {
	for range 50 {
		owner(t, func(r *rig) {
			r.connected()
			r.hooks.write = func(ctx context.Context, b []byte) error {
				if bytes.Equal(b, protocol.Commit()) {
					t.Error("a frame was written after ctx had ended")
				}
				return r.m.Write(ctx, b)
			}
			ctx, cancel := context.WithCancel(context.Background())
			c := r.send(ctx, []protocol.Step{
				{Frame: protocol.SessionStart(), Wait: time.Second}, {Frame: protocol.Commit()},
			}, nil, 0)
			r.rush = true
			cancel()
			r.clock.Advance(time.Second)
			r.rush = false
			c.want(context.Canceled)
		})
	}
}

func TestCancelWhileWaitingForTheEvent(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		ctx, cancel := context.WithCancel(context.Background())
		c := r.send(ctx, steps(protocol.SessionStart()), state(protocol.Armed), time.Hour)
		cancel()
		c.want(context.Canceled)
	})
}

// slowContext is one whose end reaches the contexts made from it a moment
// later, as can happen with any.
type slowContext struct {
	context.Context
	done chan struct{}
}

func (c slowContext) Done() <-chan struct{} { return c.done }

func (c slowContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func TestCancelIsNeverTakenForSuccess(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		for range 500 {
			ctx := slowContext{context.Background(), make(chan struct{})}
			c := r.send(ctx, steps(protocol.SessionStart()), state(protocol.Armed), time.Hour)
			close(ctx.done)
			c.want(context.Canceled)
		}
	})
}

func TestCancelDuringAWrite(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		blocked := make(chan struct{})
		writing := 0
		r.hooks.write = func(ctx context.Context, b []byte) error {
			writing++
			if writing > 1 {
				t.Error("two writes at once")
			}
			<-blocked // takes no notice of ctx
			writing--
			return r.m.Write(context.WithoutCancel(ctx), b)
		}
		ctx, cancel := context.WithCancel(context.Background())
		c := r.send(ctx, steps(protocol.SessionStart(), protocol.Commit()), nil, 0)
		cancel()
		c.want(context.Canceled)
		next := r.send(context.Background(), steps(protocol.Cancel()), nil, 0)
		if !next.running() {
			t.Fatal("wrote while the last write was still going")
		}
		close(blocked)
		next.want(nil)
		if r.count(protocol.Commit()) != 0 {
			t.Error("a frame was written after Send returned")
		}
	})
}

// A write that is slow, but comes back once the link has been given up.
func TestSlowWriteIsALostLink(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		blocked := make(chan struct{})
		r.hooks.write = func(context.Context, []byte) error { <-blocked; return errors.New("too late") }
		c := r.send(context.Background(), steps(protocol.SessionStart()), nil, 0)
		r.clock.Advance(15 * time.Second)
		c.want(link.ErrLinkLost)
		r.wantLink(link.MachineOff)
		if len(r.m.Attempts()) != 1 {
			t.Error("connected again with an old write still going")
		}
		r.hooks.write = nil
		close(blocked)
		r.clock.Advance(time.Minute)
		r.wantLink(link.Connected)
	})
}

func TestWriteThatNeverReturnsEndsRun(t *testing.T) {
	for name, meanwhile := range map[string]func(r *rig){
		"left alone":           func(*rig) {},
		"released":             func(r *rig) { r.o.Release(time.Time{}) },
		"released and retaken": func(r *rig) { r.o.Release(time.Time{}); synctest.Wait(); r.o.Acquire() },
		"link dropped":         func(r *rig) { r.m.DropLink() },
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			defer slog.SetDefault(old)
			owner(t, func(r *rig) {
				r.connected()
				blocked := make(chan struct{})
				defer close(blocked)
				r.hooks.write = func(context.Context, []byte) error { <-blocked; return nil }
				c := r.send(context.Background(), steps(protocol.SessionStart()), nil, 0)
				r.clock.Advance(time.Second)
				meanwhile(r)
				r.clock.Advance(time.Minute)
				c.want(link.ErrLinkLost)
				select {
				case <-r.ended:
				default:
					t.Fatalf("Run goes on: %+v", r.o.Status())
				}
				if !errors.Is(r.err, link.ErrStuck) {
					t.Errorf("Run = %v, want ErrStuck", r.err)
				}
				s := r.o.Status()
				if s.Note != "Bluetooth is stuck; restarting the service" || s.Link == link.Connected || s.Link == link.Connecting {
					t.Errorf("status = %+v", s)
				}
				if n := strings.Count(logged.String(), "level=ERROR"); n != 1 {
					t.Errorf("%d errors logged, want 1:\n%s", n, logged.String())
				}
				if len(r.m.Attempts()) != 1 {
					t.Error("connected again with an old write still going")
				}
			})
		})
	}
}

// lifecycled is a transport on a real Lifecycle, as link/ble is, over the fake
// machine.
type lifecycled struct {
	*fakemachine.Machine
	life      *link.Lifecycle
	closeErrs func(call int) error
	closes    int
}

func (l *lifecycled) Connect(ctx context.Context) error {
	return l.life.Connect(ctx, func(ctx context.Context) (link.Session, error) {
		if err := l.Machine.Connect(ctx); err != nil {
			return nil, err
		}
		s := &machineSession{l: l, stream: link.NewStream(link.Buffer), stop: make(chan struct{})}
		go func() {
			for b := range l.Machine.Notifications() {
				s.stream.Push(b)
			}
		}()
		return s, nil
	})
}
func (l *lifecycled) Notifications() <-chan []byte { return l.life.Notifications() }
func (l *lifecycled) Disconnect() error            { return l.life.Disconnect() }

type machineSession struct {
	l      *lifecycled
	stream *link.Stream
	once   sync.Once
	stop   chan struct{}
}

func (s *machineSession) Stream() *link.Stream { return s.stream }
func (s *machineSession) Alive() bool          { return true }
func (s *machineSession) Watch(func())         { <-s.stop }
func (s *machineSession) Close() error {
	s.once.Do(func() { close(s.stop) })
	s.l.closes++
	if err := s.l.closeErrs(s.l.closes); err != nil {
		return err
	}
	return s.l.Machine.Disconnect()
}

func TestReleaseWithASessionThatFailsToClose(t *testing.T) {
	stillThere := errors.New("still connected")
	for name, closeErrs := range map[string]func(int) error{
		"once": func(call int) error {
			if call == 1 {
				return stillThere
			}
			return nil
		},
		"always": func(int) error { return stillThere },
	} {
		t.Run(name, func(t *testing.T) {
			owner(t, func(r *rig) {
				l := &lifecycled{Machine: r.m, life: link.NewLifecycle(30*time.Second, time.Second), closeErrs: closeErrs}
				r.o = link.NewOwner(l, r.clock)
				r.connected()
				r.o.Release(time.Time{})
				r.wantLink(link.Releasing)
				if note := r.o.Status().Note; note != link.NoteHeld {
					t.Errorf("note = %q", note)
				}
				r.clock.Advance(time.Hour)
				free := r.m.HoldByApp(true) == nil
				if name == "once" {
					r.wantLink(link.Released)
					if !free || l.closes != 2 {
						t.Errorf("free = %v after %d closes", free, l.closes)
					}
				} else {
					r.wantLink(link.Releasing)
					if free || l.closes < 10 {
						t.Errorf("free = %v after %d closes", free, l.closes)
					}
					r.m.Disconnect() // for the goroutine that reads it
				}
			})
		})
	}
}

func TestAFailingDisconnectIsLoggedOnce(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	owner(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		r.hooks.disconnect = func() error { r.m.Disconnect(); return link.ErrTeardownTimeout }
		r.run()
		r.clock.Advance(24 * time.Hour)
		if n := strings.Count(logged.String(), "\n"); n > 3 {
			t.Errorf("%d log lines in a day", n)
		}
	})
}

// The machine shows Loading for a moment after a connection, without a load.
func TestLoadingIsShownOnlyForALoad(t *testing.T) {
	owner(t, func(r *rig) {
		r.m.StartInAuto()
		updates, cancel := r.o.Subscribe()
		var states []protocol.State
		done := make(chan struct{})
		go func() {
			defer close(done)
			for s := range updates {
				if n := len(states); n == 0 || states[n-1] != s.Machine.State {
					states = append(states, s.Machine.State)
				}
			}
		}()
		r.connected()
		c := r.send(context.Background(), nil, state(protocol.Loading), time.Second)
		r.m.SetState(0x1D) // late
		r.m.SetState(0x41)
		r.clock.Advance(time.Second)
		c.want(link.ErrTimeout)
		r.armed()
		cancel()
		<-done
		want := []protocol.State{protocol.Unknown, protocol.AutoSelector, protocol.Loading, protocol.Armed}
		if !slices.Equal(states, want) {
			t.Errorf("states = %v, want %v", states, want)
		}
	})
}

func TestTheLastWeightReachesASubscriberThatWasBehind(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		slow, cancelSlow := r.o.Subscribe() // the first status is not read yet
		defer cancelSlow()
		quick, cancelQuick := r.o.Subscribe()
		<-quick
		r.m.Weigh(123, 45)
		r.clock.Advance(time.Second)
		<-slow
		r.clock.Advance(time.Second)
		select {
		case s := <-slow:
			if s.Machine.WaterG != 123 || s.Machine.CoffeeG != 45 {
				t.Errorf("machine = %+v", s.Machine)
			}
		default:
			t.Error("the last weight never came")
		}
		cancelQuick()
		n := 0
		for range quick {
			n++
		}
		if n > 2 {
			t.Errorf("the one that kept up got %d updates", n)
		}
	})
}

func TestNoNoteForACommitThatWasNeverWritten(t *testing.T) {
	for name, prepare := range map[string]func(r *rig, cancel func()){
		"cancelled": func(r *rig, cancel func()) {
			r.hooks.write = func(ctx context.Context, b []byte) error { cancel(); <-ctx.Done(); return ctx.Err() }
		},
		"not connected": func(r *rig, _ func()) {
			r.hooks.write = func(context.Context, []byte) error { return link.ErrNotConnected }
		},
	} {
		t.Run(name, func(t *testing.T) {
			owner(t, func(r *rig) {
				r.connected()
				r.armed()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				prepare(r, cancel)
				if c := r.send(ctx, steps(protocol.Commit()), nil, 0); c.running() || c.err == nil {
					t.Fatal("the commit went out")
				}
				r.m.DropLink()
				synctest.Wait()
				if note := r.o.Status().Note; note != "" {
					t.Errorf("note = %q", note)
				}
			})
		})
	}
}

// One preset was written and the next was not: the set is incomplete.
func TestNoteStaysForThePresetBeforeAFailedOne(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true }) // the owner hears nothing of it
		frames, err := protocol.SavePresets(example(), example(), example())
		if err != nil {
			t.Fatal(err)
		}
		r.send(context.Background(), steps(frames[0]), nil, 0).want(nil)
		r.m.FailNextWrite()
		r.send(context.Background(), steps(frames[1]), nil, 0)
		r.m.DropLink()
		synctest.Wait()
		if note := r.o.Status().Note; note != link.NotePresets {
			t.Errorf("note = %q", note)
		}
	})
}

func TestReleaseAndAcquireDuringConnectIsNoFailure(t *testing.T) {
	owner(t, func(r *rig) {
		hold := make(chan struct{})
		attempts := 0
		r.hooks.connect = func(ctx context.Context) error {
			if attempts++; attempts > 1 {
				return r.m.Connect(ctx)
			}
			<-ctx.Done()
			<-hold // Acquire comes before it has returned
			return ctx.Err()
		}
		r.run()
		r.o.Release(time.Time{})
		synctest.Wait()
		r.o.Acquire()
		synctest.Wait()
		updates, cancel := r.o.Subscribe()
		close(hold)
		synctest.Wait()
		if attempts != 2 {
			t.Errorf("%d attempts, want the second at once", attempts)
		}
		cancel()
		for s := range updates {
			if s.Link == link.MachineOff {
				t.Error("a cancelled attempt was taken for a failure")
			}
		}
	})
}

func TestAcquireDuringDisconnectConnectsAtOnce(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		hold := make(chan struct{})
		r.hooks.disconnect = func() error { <-hold; return r.m.Disconnect() }
		r.o.Release(time.Time{})
		synctest.Wait()
		r.o.Acquire()
		synctest.Wait()
		close(hold)
		synctest.Wait()
		if n := len(r.m.Attempts()); n != 2 {
			t.Errorf("%d attempts, want the second at once", n)
		}
	})
}

func TestFailedWriteEndsTheSend(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.m.FailNextWrite()
		c := r.send(context.Background(), steps(protocol.SessionStart(), protocol.Commit()), nil, 0)
		if c.running() || c.err == nil {
			t.Fatal("the failure was not reported")
		}
		r.clock.Advance(time.Minute)
		r.wantFrames(handshake, "after the failure")
		r.wantLink(link.Connected)
	})
}

// The news of a brew is over when the machine says that the brew is.
func TestTheBrewNoteEndsWithTheBrew(t *testing.T) {
	for code, stays := range map[byte]bool{0x24: false, 0x41: false, 0x01: false, 0x10: true, 0x0C: true} {
		owner(t, func(r *rig) {
			r.connected()
			r.m.SetState(0x22)
			r.m.DropLink()
			r.clock.Advance(3 * time.Second)
			r.wantLink(link.Connected)
			if note := r.o.Status().Note; note != link.NoteBrew {
				t.Fatalf("note = %q while it brews", note)
			}
			r.m.SetState(code)
			synctest.Wait()
			if note := r.o.Status().Note; (note == link.NoteBrew) != stays {
				t.Errorf("after %#02x the note is %q", code, note)
			}
		})
	}
	// What is read from the answer to the handshake is not the machine's word.
	owner(t, func(r *rig) {
		r.connected()
		r.m.SetState(0x22)
		r.m.DropLink()
		r.m.SetState(0x41)
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		r.clock.Advance(3 * time.Second)
		if s := r.o.Status(); !s.StateInferred || s.Note != link.NoteBrew {
			t.Errorf("status = %+v", s)
		}
	})
}

func TestDropDuringSendReturnsLinkLost(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.armed()
		before := len(r.m.Frames())
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true }) // or it says at once that it is brewing
		r.m.DropAfter(1)
		c := r.send(context.Background(), []protocol.Step{
			{Frame: protocol.Commit(), Wait: time.Second}, {Frame: protocol.Start()},
		}, state(protocol.Brewing), time.Minute)
		c.want(link.ErrLinkLost)
		s := r.o.Status()
		if s.Link != link.Connecting || s.Machine != (protocol.Event{}) || s.Note != "Link lost during brew" {
			t.Errorf("status = %+v", s)
		}
		r.clock.Advance(time.Hour)
		r.wantLink(link.Connected)
		r.wantFrames(before+1+handshake, "after the reconnect")
		if r.count(protocol.Commit()) != 1 || r.count(protocol.Start()) != 0 || r.m.Starts() != 1 {
			t.Errorf("commit %d, start %d, brews %d", r.count(protocol.Commit()), r.count(protocol.Start()), r.m.Starts())
		}
	})
}

func TestNothingQueuedSurvivesADrop(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		a := r.send(context.Background(), steps(protocol.SessionStart()), state(protocol.Armed), time.Hour)
		b := r.send(context.Background(), steps(protocol.Commit()), nil, 0)
		r.m.DropLink()
		a.want(link.ErrLinkLost)
		b.want(link.ErrLinkLost)
		r.clock.Advance(time.Hour)
		if r.count(protocol.Commit()) != 0 {
			t.Error("a queued frame was written")
		}
	})
}

func TestNoteAfterADrop(t *testing.T) {
	for _, c := range []struct {
		name  string
		state byte
		note  string
	}{
		{"idle", 0x01, ""},
		{"armed", 0x1F, ""},
		{"committed", 0x1E, "Link lost during brew"},
		{"grinding", 0x22, "Link lost during brew"},
		{"pouring", 0x3B, "Link lost during brew"},
		{"done", 0x24, ""},
		{"saving", 0x43, "Link lost while saving presets"},
		{"saved", 0x25, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			owner(t, func(r *rig) {
				r.connected()
				r.m.SetState(c.state)
				synctest.Wait()
				r.m.DropLink()
				synctest.Wait()
				if got := r.o.Status().Note; got != c.note {
					t.Fatalf("note = %q, want %q", got, c.note)
				}
				r.clock.Advance(time.Hour)
				r.wantLink(link.Connected)
				failed := r.send(context.Background(), steps(protocol.SessionStart()), state(protocol.Paused), 0)
				failed.want(link.ErrTimeout)
				if got := r.o.Status().Note; got != c.note {
					t.Errorf("note = %q after a failed Send, want %q", got, c.note)
				}
				r.send(context.Background(), steps(protocol.SessionStart()), nil, 0).want(nil)
				if got := r.o.Status().Note; got != "" {
					t.Errorf("note = %q after a successful Send", got)
				}
			})
		})
	}
}

// The first preset has gone out but the machine has not said that it is saving.
func TestNoteWhenPresetsWereJustWritten(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		frames, err := protocol.SavePresets(example(), example(), example())
		if err != nil {
			t.Fatal(err)
		}
		r.m.DropAfter(1)
		r.send(context.Background(), steps(frames...), nil, 0).want(link.ErrLinkLost)
		if got := r.o.Status().Note; got != "Link lost while saving presets" {
			t.Errorf("note = %q", got)
		}
	})
}

func TestReleaseAndAcquire(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.o.Release(time.Time{})
		r.wantLink(link.Released)
		if s := r.o.Status(); !s.ReleasedUntil.IsZero() || s.Machine != (protocol.Event{}) {
			t.Errorf("status = %+v", s)
		}
		if err := r.m.HoldByApp(true); err != nil {
			t.Fatalf("the app cannot connect: %v", err)
		}
		attempts := len(r.m.Attempts())
		r.clock.Advance(48 * time.Hour)
		r.wantLink(link.Released)
		if len(r.m.Attempts()) != attempts {
			t.Error("tried to connect while released")
		}
		if _, err := r.o.Send(context.Background(), steps(protocol.Cancel()), nil, 0); !errors.Is(err, link.ErrNotConnected) {
			t.Errorf("Send = %v", err)
		}
		r.m.HoldByApp(false)
		r.o.Acquire()
		r.wantLink(link.Connecting)
		r.clock.Advance(3 * time.Second)
		r.wantLink(link.Connected)
	})
}

func TestReleaseUntil(t *testing.T) {
	owner(t, func(r *rig) {
		// Before Run, as after a restart.
		until := start.Add(2 * time.Hour)
		r.o.Release(until)
		r.run()
		r.wantLink(link.Released)
		if s := r.o.Status(); !s.ReleasedUntil.Equal(until) {
			t.Errorf("until = %v", s.ReleasedUntil)
		}
		r.clock.Advance(2*time.Hour - time.Second)
		r.wantLink(link.Released)
		if n := len(r.m.Attempts()); n != 0 {
			t.Errorf("%d attempts while released", n)
		}
		r.clock.Advance(4 * time.Second)
		r.wantLink(link.Connected)
		if s := r.o.Status(); !s.ReleasedUntil.IsZero() {
			t.Errorf("until = %v after it passed", s.ReleasedUntil)
		}
	})
}

func TestReleaseWhileTheMachineIsOff(t *testing.T) {
	owner(t, func(r *rig) {
		r.m.PowerOff()
		r.run()
		r.clock.Advance(time.Hour)
		r.o.Release(time.Time{})
		r.wantLink(link.Released)
		// Taking it back tries at once, not when an old pause is over.
		r.m.PowerOn()
		r.o.Acquire()
		r.clock.Advance(3 * time.Second)
		r.wantLink(link.Connected)
	})
}

func TestReleaseDuringConnect(t *testing.T) {
	owner(t, func(r *rig) {
		var order []string
		r.hooks.connect = func(ctx context.Context) error {
			<-ctx.Done()
			order = append(order, "connect cancelled")
			return ctx.Err()
		}
		r.hooks.disconnect = func() error {
			order = append(order, "disconnect")
			return r.m.Disconnect()
		}
		r.run()
		r.o.Release(time.Time{})
		r.wantLink(link.Released)
		if want := []string{"connect cancelled", "disconnect"}; !slices.Equal(order, want) {
			t.Errorf("order = %v, want %v", order, want)
		}
	})
}

// Connect may succeed although it was being cancelled.
func TestReleaseWinsOverAConnectThatSucceeds(t *testing.T) {
	owner(t, func(r *rig) {
		r.hooks.connect = func(ctx context.Context) error {
			<-ctx.Done()
			return r.m.Connect(context.WithoutCancel(ctx))
		}
		r.run()
		r.o.Release(time.Time{})
		r.wantLink(link.Released)
		r.wantFrames(0, "in all")
		if err := r.m.HoldByApp(true); err != nil {
			t.Errorf("still connected: %v", err)
		}
	})
}

func TestReleaseDuringSend(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		c := r.send(context.Background(), []protocol.Step{
			{Frame: protocol.SessionStart(), Wait: time.Second}, {Frame: protocol.Commit()},
		}, nil, 0)
		r.o.Release(time.Time{})
		synctest.Wait()
		if c.running() || !errors.Is(c.err, link.ErrLinkLost) && !errors.Is(c.err, link.ErrNotConnected) {
			t.Fatalf("Send = %v", c.err)
		}
		r.wantLink(link.Released)
		r.clock.Advance(time.Hour)
		if r.count(protocol.Commit()) != 0 {
			t.Error("a frame was written after the release")
		}
	})
}

func TestReleaseWorksDuringABrew(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.m.SetState(0x10)
		r.o.Release(time.Time{})
		r.wantLink(link.Released)
		if note := r.o.Status().Note; note != "" {
			t.Errorf("note = %q, although the link was let go on purpose", note)
		}
	})
}

func TestReleaseIsReportedOnlyOnceLetGo(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		tries := 0
		r.hooks.disconnect = func() error { tries++; return errors.New("still connected") }
		r.o.Release(time.Time{})
		r.wantLink(link.Releasing)
		if note := r.o.Status().Note; !strings.Contains(note, "let go") {
			t.Errorf("note = %q", note)
		}
		r.clock.Advance(10 * time.Minute)
		r.wantLink(link.Releasing)
		if tries < 5 {
			t.Errorf("%d tries, want it to keep trying", tries)
		}
		r.hooks.disconnect = nil
		r.clock.Advance(time.Minute)
		r.wantLink(link.Released)
		if note := r.o.Status().Note; note != "" {
			t.Errorf("note = %q", note)
		}
	})
}

func TestAWeightKeepsTheState(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.m.SetState(0x0C)
		r.m.Weigh(120, 80)
		synctest.Wait()
		s := r.o.Status().Machine
		if s.State != protocol.Error || s.Raw != 0x0C || s.ErrorCode != 0x0C || s.WaterG != 120 || s.CoffeeG != 80 || s.Firmware == "" {
			t.Errorf("machine = %+v", s)
		}
		r.m.SetState(0x01)
		synctest.Wait()
		s = r.o.Status().Machine
		if s.State != protocol.Idle || s.ErrorCode != 0 || s.WaterG != 120 {
			t.Errorf("machine = %+v", s)
		}
		r.m.PowerOff()
		r.wantLink(link.Connecting)
		if s := r.o.Status().Machine; s != (protocol.Event{}) {
			t.Errorf("machine = %+v after the drop", s)
		}
	})
}

func TestSubscribersSeeEveryChangeInOrder(t *testing.T) {
	owner(t, func(r *rig) {
		updates, cancel := r.o.Subscribe()
		var links []link.LinkState
		var raws []byte
		done := make(chan struct{})
		go func() {
			defer close(done)
			for s := range updates {
				if len(links) == 0 || links[len(links)-1] != s.Link {
					links = append(links, s.Link)
				}
				if raw := s.Machine.Raw; len(raws) == 0 || raws[len(raws)-1] != raw {
					raws = append(raws, raw)
				}
			}
		}()
		r.connected()
		for _, raw := range []byte{0x1F, 0x1E, 0x22, 0x10, 0x24, 0x01} {
			r.m.SetState(raw) // in a burst
		}
		synctest.Wait()
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		r.o.Release(time.Time{})
		synctest.Wait()
		cancel()
		cancel()
		<-done
		wantLinks := []link.LinkState{link.Connecting, link.Connected, link.Connecting, link.MachineOff, link.Releasing, link.Released}
		if !slices.Equal(links, wantLinks) {
			t.Errorf("links = %v, want %v", links, wantLinks)
		}
		wantRaws := []byte{0, 0x01, 0x1F, 0x1E, 0x22, 0x10, 0x24, 0x01, 0}
		if !slices.Equal(raws, wantRaws) {
			t.Errorf("states = % x, want % x", raws, wantRaws)
		}
	})
}

func TestWeightsAreThinnedOut(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		updates, cancel := r.o.Subscribe()
		defer cancel()
		var got []float64
		go func() {
			for s := range updates {
				got = append(got, s.Machine.WaterG)
			}
		}()
		for i := range 100 { // ten seconds of them
			r.m.Weigh(float64(i+1), 0)
			r.clock.Advance(100 * time.Millisecond)
		}
		r.clock.Advance(time.Second)
		if len(got) < 20 || len(got) > 55 {
			t.Errorf("%d updates in ten seconds", len(got))
		}
		if got[len(got)-1] != 100 {
			t.Errorf("last = %v, want the final weight", got[len(got)-1])
		}
	})
}

func TestAnAbandonedSubscriberIsCutOff(t *testing.T) {
	owner(t, func(r *rig) {
		abandoned, cancel := r.o.Subscribe()
		r.connected()
		for i := range 5000 {
			r.m.Weigh(float64(i%100), 0)
			r.m.SetState([]byte{0x10, 0x23}[i%2])
			synctest.Wait()
		}
		if s := r.o.Status(); s.Machine.Raw != 0x23 {
			t.Errorf("the owner fell behind: %+v", s.Machine)
		}
		// What it did get is complete up to where it ends.
		n := 0
		var last link.Status
		for s := range abandoned {
			if n++; n > 10 && s.Machine.Raw == last.Machine.Raw {
				t.Errorf("a change is missing at update %d", n)
			}
			last = s
		}
		if n == 0 || n > 200 {
			t.Errorf("%d updates were kept", n)
		}
		cancel()
		fresh, cancel := r.o.Subscribe()
		defer cancel()
		if s := <-fresh; s != r.o.Status() {
			t.Errorf("first update = %+v, want the current status", s)
		}
	})
}

func TestRunDisconnectsWhenItEnds(t *testing.T) {
	owner(t, func(r *rig) {
		updates, _ := r.o.Subscribe()
		r.connected()
		c := r.send(context.Background(), steps(protocol.SessionStart()), state(protocol.Armed), time.Hour)
		r.stop()
		if r.err != nil {
			t.Errorf("Run = %v", r.err)
		}
		if c.running() || c.err == nil {
			t.Fatal("Send outlived Run")
		}
		if err := r.m.HoldByApp(true); err != nil {
			t.Errorf("still connected: %v", err)
		}
		for range updates { // until it is closed
		}
		if _, open := <-first(r.o.Subscribe()); open {
			t.Error("Subscribe after Run gave an open channel")
		}
		if _, err := r.o.Send(context.Background(), nil, nil, 0); !errors.Is(err, link.ErrNotConnected) {
			t.Errorf("Send = %v", err)
		}
		r.wantLink(link.Released)
	})
}

func first[A, B any](a A, _ B) A { return a }

func TestRunEndsDuringConnectAndDuringAPause(t *testing.T) {
	for _, d := range []time.Duration{0, 30 * time.Second} {
		owner(t, func(r *rig) {
			r.m.PowerOff()
			r.run()
			r.clock.Advance(d)
			r.stop()
		})
	}
}

func TestReleaseGoesStraightToReleasing(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		updates, cancel := r.o.Subscribe()
		r.o.Release(time.Time{})
		synctest.Wait()
		cancel()
		var links []link.LinkState
		for s := range updates {
			links = append(links, s.Link)
		}
		if want := []link.LinkState{link.Connected, link.Releasing, link.Released}; !slices.Equal(links, want) {
			t.Errorf("links = %v, want %v", links, want)
		}
	})
}

func TestRunEndsWithAWriteThatNeverReturns(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		blocked := make(chan struct{})
		r.hooks.write = func(context.Context, []byte) error { <-blocked; return nil }
		r.send(context.Background(), steps(protocol.SessionStart()), nil, 0)
		stopped := make(chan struct{})
		go func() { r.stop(); close(stopped) }()
		r.clock.Advance(10 * time.Second)
		<-stopped
		if !errors.Is(r.err, link.ErrStuck) {
			t.Errorf("Run = %v, want ErrStuck", r.err)
		}
		close(blocked)
	})
}

// With the real clock, whose time a synctest bubble runs by itself.
func TestSystemClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := fakemachine.New(link.SystemClock(), t.Errorf)
		o := link.NewOwner(m, link.SystemClock())
		ctx, cancel := context.WithCancel(context.Background())
		go m.Run(ctx)
		go o.Run(ctx)
		time.Sleep(3 * time.Second)
		load, err := protocol.LoadSteps(example())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.Send(ctx, load, state(protocol.Armed), protocol.ArmTimeout); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Send(ctx, steps(protocol.Commit()), state(protocol.Brewing), 8*time.Second); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		if s := o.Status().Machine; s.State != protocol.Brewing || s.WaterG < 50 {
			t.Errorf("machine = %+v, want it pouring", s)
		}
		if _, err := o.Send(ctx, nil, state(protocol.Done), time.Minute); err != nil {
			t.Fatal(err)
		}
		cancel()
	})
}

func TestRunEndsWhenDisconnectFails(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.hooks.disconnect = func() error { return link.ErrTeardownTimeout }
		r.stop()
		r.wantLink(link.Releasing)
	})
}

// onLifecycle is a transport on a real Lifecycle, with the bounds of link/ble,
// whose attempts the test writes.
type onLifecycle struct {
	*link.Lifecycle
	attempt func(ctx context.Context, hang <-chan struct{}) (link.Session, error)
	hang    chan struct{} // closed when the test is over
	begun   atomic.Int32
}

func (l *onLifecycle) Connect(ctx context.Context) error {
	return l.Lifecycle.Connect(ctx, func(ctx context.Context) (link.Session, error) {
		l.begun.Add(1)
		return l.attempt(ctx, l.hang)
	})
}

func (l *onLifecycle) Write(context.Context, []byte) error { return nil }

// quiet is a session that says one thing and then nothing, and whose Close the
// test writes.
type quiet struct {
	stream *link.Stream
	close  func() error
}

func (q quiet) Stream() *link.Stream { return q.stream }
func (q quiet) Alive() bool          { return true }
func (q quiet) Watch(func())         {}
func (q quiet) Close() error         { return q.close() }

// real runs an owner on a real Lifecycle and the real clock, whose time the
// synctest bubble runs by itself.
func real(t *testing.T, attempt func(ctx context.Context, hang <-chan struct{}) (link.Session, error), test func(o *link.Owner, l *onLifecycle, ended <-chan error)) (logged string) {
	t.Helper()
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	synctest.Test(t, func(t *testing.T) {
		l := &onLifecycle{Lifecycle: link.NewLifecycle(30*time.Second, time.Second), attempt: attempt, hang: make(chan struct{})}
		o := link.NewOwner(l, link.SystemClock())
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() { ended <- o.Run(ctx) }()
		test(o, l, ended)
		close(l.hang)
		cancel()
		time.Sleep(time.Hour) // everything that can end does
	})
	return log.String()
}

func wantStuck(t *testing.T, o *link.Owner, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if !errors.Is(err, link.ErrStuck) {
			t.Errorf("Run = %v, want ErrStuck", err)
		}
	default:
		t.Errorf("Run goes on: %+v", o.Status())
	}
	if s := o.Status(); s.Note != link.NoteStuck || s.Link == link.Connected || s.Link == link.Connecting {
		t.Errorf("status = %+v", s)
	}
}

func TestAnAttemptThatNeverReturnsEndsRun(t *testing.T) {
	for name, meanwhile := range map[string]func(*link.Owner){
		"left alone": func(*link.Owner) { time.Sleep(4 * time.Minute) },
		"released":   func(o *link.Owner) { o.Release(time.Time{}); time.Sleep(4 * time.Minute) },
		"released and retaken": func(o *link.Owner) {
			for range 8 { // neither may start the wait again
				time.Sleep(20 * time.Second)
				o.Release(time.Time{})
				time.Sleep(10 * time.Second)
				o.Acquire()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			logged := real(t, func(_ context.Context, hang <-chan struct{}) (link.Session, error) {
				<-hang
				return nil, errors.New("too late")
			}, func(o *link.Owner, l *onLifecycle, ended <-chan error) {
				time.Sleep(90 * time.Second)
				select {
				case err := <-ended:
					t.Errorf("Run = %v after 90 s; that may still pass", err)
				default:
				}
				meanwhile(o)
				wantStuck(t, o, ended)
				if n := l.begun.Load(); n != 1 {
					t.Errorf("%d attempts at once", n)
				}
			})
			if n := strings.Count(logged, "level=ERROR"); n != 1 {
				t.Errorf("%d errors logged, want 1:\n%s", n, logged)
			}
		})
	}
}

func TestATeardownThatNeverFinishesDuringReleaseEndsRun(t *testing.T) {
	real(t, func(_ context.Context, hang <-chan struct{}) (link.Session, error) {
		return quiet{link.NewStream(1), func() error { <-hang; return nil }}, nil
	}, func(o *link.Owner, l *onLifecycle, ended <-chan error) {
		time.Sleep(time.Second)
		o.Release(time.Time{})
		time.Sleep(time.Minute)
		if s := o.Status(); s.Link != link.Releasing || s.Note != link.NoteHeld {
			t.Errorf("status = %+v", s)
		}
		time.Sleep(3 * time.Minute)
		wantStuck(t, o, ended)
	})
}

func TestAMachineThatIsOffIsNeverStuck(t *testing.T) {
	real(t, func(ctx context.Context, _ <-chan struct{}) (link.Session, error) {
		<-ctx.Done()
		return nil, fmt.Errorf("%w: %w", link.ErrNotFound, ctx.Err())
	}, func(o *link.Owner, l *onLifecycle, ended <-chan error) {
		for range 3 * 24 {
			time.Sleep(time.Hour)
			o.Release(time.Time{})
			time.Sleep(time.Minute)
			o.Acquire()
		}
		if len(ended) != 0 {
			t.Errorf("Run = %v", <-ended)
		}
		if s := o.Status(); s.Note != "" {
			t.Errorf("status = %+v", s)
		}
	})
}

// Every attempt outlasts its context by far, but ends.
func TestSlowAttemptsThatEndAreNotStuck(t *testing.T) {
	real(t, func(context.Context, <-chan struct{}) (link.Session, error) {
		time.Sleep(100 * time.Second)
		return nil, errors.New("connection refused")
	}, func(o *link.Owner, l *onLifecycle, ended <-chan error) {
		time.Sleep(6 * time.Hour)
		if len(ended) != 0 {
			t.Errorf("Run = %v after %d attempts", <-ended, l.begun.Load())
		}
	})
}

func TestRunEndsWhenDisconnectHangs(t *testing.T) {
	for _, quit := range []bool{false, true} {
		owner(t, func(r *rig) {
			r.connected()
			hang := make(chan struct{})
			defer close(hang)
			r.hooks.disconnect = func() error { <-hang; return nil }
			if quit {
				go r.stop()
			} else {
				r.o.Release(time.Time{})
			}
			synctest.Wait()
			// systemd kills a service that takes 90 s to stop.
			wait := 4 * time.Minute
			if quit {
				wait = time.Minute
			}
			r.clock.Advance(wait)
			select {
			case <-r.ended:
				if !errors.Is(r.err, link.ErrStuck) {
					t.Errorf("Run = %v, want ErrStuck", r.err)
				}
			default:
				t.Errorf("Run goes on (quit %v): %+v", quit, r.o.Status())
			}
		})
	}
}

func TestConnectingToAnArmedMachine(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.armed()
		r.m.DropLink()
		r.clock.Advance(3 * time.Second)
		r.wantLink(link.Connected)
		if s := r.o.Status().Machine; s.State != protocol.Armed || s.Raw != 0x1F || s.Kind != 0 || s.HasState {
			t.Errorf("machine = %+v, want it armed", s)
		}
		// What the acknowledgement says is not the change a Send waits for.
		c := r.send(context.Background(), steps(protocol.StatusQuery()), state(protocol.Armed), time.Second)
		if !c.running() {
			t.Errorf("Send = %+v, %v", c.event, c.err)
		}
		r.clock.Advance(time.Second)
		r.m.SetState(0x01)
		synctest.Wait()
		if s := r.o.Status().Machine; s.State != protocol.Idle {
			t.Errorf("machine = %+v after a state report", s)
		}
	})
}

// Frames from docs/captures, in orders the machine or Linux may bring them.
func TestStateReportWinsOverTheAcknowledgement(t *testing.T) {
	const (
		ackRest    = "580207561f1c000000c1000000000000000000000000001000410373"
		ackLoading = "580207561f1c000000c10000000000000000000000000010001deaeb"
		ackArmed   = "580207561f1c000000c10000000000000000000000000010001ff8c8"
		otherAck   = "580207a41f0c000000c190b8" // of another command, with no data
		rest       = "580207571f10000000c1410000009a25"
		loading    = "580207571f10000000c11d000000b867"
		armed      = "580207571f10000000c11f000000ce5e"
	)
	short := hex.EncodeToString(protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: 0x1F56, Payload: []byte{0xC1}}))
	for _, c := range []struct {
		name   string
		frames []string
		want   protocol.State
	}{
		{"acknowledgement alone", []string{ackArmed}, protocol.Armed},
		{"report after it", []string{ackArmed, rest}, protocol.AutoSelector},
		{"report before it", []string{armed, ackRest}, protocol.Armed},
		{"report before two", []string{rest, ackArmed, ackArmed}, protocol.AutoSelector},
		{"loading in it", []string{ackLoading}, protocol.Unknown},
		{"loading reported before it", []string{loading, ackRest}, protocol.AutoSelector},
		{"loading in it after a report", []string{rest, ackLoading}, protocol.AutoSelector},
		{"short", []string{short, otherAck}, protocol.Unknown},
		{"short after a report", []string{armed, short}, protocol.Armed},
	} {
		t.Run(c.name, func(t *testing.T) {
			real(t, func(context.Context, <-chan struct{}) (link.Session, error) {
				stream := link.NewStream(link.Buffer)
				for _, f := range c.frames {
					b, err := hex.DecodeString(f)
					if err != nil {
						t.Error(err)
					}
					stream.Push(b)
				}
				return quiet{stream, func() error { return nil }}, nil
			}, func(o *link.Owner, _ *onLifecycle, _ <-chan error) {
				time.Sleep(3 * time.Second)
				if s := o.Status(); s.Link != link.Connected || s.Machine.State != c.want {
					t.Errorf("status = %+v, want %v", s, c.want)
				}
			})
		})
	}
}

// The first load after connecting to an armed machine: its answer to the load's
// own handshake says Armed, about the old recipe.
func TestAnAcknowledgementNeverEndsAWait(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.armed()
		r.m.DropLink()
		r.clock.Advance(3 * time.Second)
		r.wantLink(link.Connected)
		load := r.loadSteps()
		before := len(r.m.Frames())
		matchedAfter := -1
		c := r.send(context.Background(), load, func(e protocol.Event) bool {
			if e.Kind == protocol.KindAck && (e.HasState || e.Raw != 0 || e.ErrorCode != 0) {
				t.Errorf("wait was given %+v", e)
			}
			if e.State != protocol.Armed { // it does not look at Kind
				return false
			}
			matchedAfter = len(r.m.Frames()) - before
			return true
		}, protocol.ArmTimeout)
		r.clock.Advance(5 * time.Second)
		c.want(nil)
		if matchedAfter != len(load) || c.event.Kind != protocol.KindState {
			t.Errorf("matched %+v after %d frames, want a state report after %d", c.event, matchedAfter, len(load))
		}
	})
}

func TestStatusSaysWhetherTheStateIsInferred(t *testing.T) {
	owner(t, func(r *rig) {
		want := func(when string, s protocol.State, inferred bool) {
			t.Helper()
			synctest.Wait()
			if got := r.o.Status(); got.Machine.State != s || got.StateInferred != inferred {
				t.Errorf("%s: state %v, inferred %v, want %v, %v", when, got.Machine.State, got.StateInferred, s, inferred)
			}
		}
		r.connected()
		want("reported on connecting", protocol.Idle, false)
		r.armed()
		r.m.DropLink()
		want("after a drop", protocol.Unknown, false)
		r.clock.Advance(3 * time.Second)
		want("armed, after connecting", protocol.Armed, true)
		updates, cancel := r.o.Subscribe()
		defer cancel()
		<-updates
		r.m.SetState(0x1F) // the same state, now reported
		want("reported", protocol.Armed, false)
		select {
		case s := <-updates:
			if s.StateInferred {
				t.Errorf("update = %+v", s)
			}
		default:
			t.Error("subscribers were not told")
		}
		r.send(context.Background(), steps(protocol.StatusQuery()), nil, 0).want(nil)
		want("after another acknowledgement", protocol.Armed, false)
		r.m.DropLink()
		r.clock.Advance(3 * time.Second)
		want("armed again", protocol.Armed, true)
		r.m.DropLink()
		want("dropped while inferred", protocol.Unknown, false)
	})
}
