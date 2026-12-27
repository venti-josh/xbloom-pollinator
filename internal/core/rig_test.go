package core

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Command codes, from docs/protocol.md.
const (
	cmdRecipe = 0x1F41
	cmdCommit = 0x1F42
	cmdStart  = 0x9E46
	cmdCancel = 0x9E47
	cmdPreset = 0x2CF6
	cmdMode   = 0x2CF7
	cmdState  = 0x1F57
)

var began = time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)

// wallClock is a clock that can be set, as when a Pi learns the time. Its
// timers do not notice.
type wallClock struct {
	*fakemachine.Clock
	mu     sync.Mutex
	offset time.Duration
}

func (c *wallClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Clock.Now().Add(c.offset)
}

func (c *wallClock) step(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// transport stands between the owner and the fake machine.
type transport struct {
	*fakemachine.Machine
	mu     sync.Mutex
	filter func(packet []byte) [][]byte // what arrives instead of a packet
	write  func(frame []byte)           // called before each write
}

func (t *transport) Write(ctx context.Context, b []byte) error {
	t.mu.Lock()
	write := t.write
	t.mu.Unlock()
	if write != nil {
		write(b)
	}
	return t.Machine.Write(ctx, b)
}

func (t *transport) Notifications() <-chan []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	in := t.Machine.Notifications()
	out := make(chan []byte, 1000)
	go func() {
		defer close(out)
		for b := range in {
			t.mu.Lock()
			filter := t.filter
			t.mu.Unlock()
			if filter == nil {
				out <- b
				continue
			}
			for _, p := range filter(b) {
				out <- p
			}
		}
	}()
	return out
}

func stateOf(packet []byte) byte {
	if f, err := protocol.Decode(packet); err == nil && f.Cmd == cmdState {
		return f.Payload[1]
	}
	return 0
}

func stateReport(code byte) []byte {
	return protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: cmdState, Payload: []byte{0xC1, code, 0, 0, 0}})
}

// swap makes the notification of state a arrive after the packet following it.
func swap(a byte) func([]byte) [][]byte {
	var held []byte
	return func(b []byte) [][]byte {
		if held != nil {
			out := [][]byte{b, held}
			held = nil
			return out
		}
		if stateOf(b) == a {
			held = b
			return nil
		}
		return [][]byte{b}
	}
}

// lose drops the notifications of a state.
func lose(states ...byte) func([]byte) [][]byte {
	return func(b []byte) [][]byte {
		for _, s := range states {
			if stateOf(b) == s {
				return nil
			}
		}
		return [][]byte{b}
	}
}

type rig struct {
	*testing.T
	clock *fakemachine.Clock
	wall  *wallClock
	m     *fakemachine.Machine
	tr    *transport
	o     *link.Owner
	lib   *library.Library
	path  string
	s     *Service
	stop  func() // the service, then the owner
}

// service runs test in a synctest bubble, which fails if a goroutine is left
// over, with a service whose owner has not begun to connect.
func service(t *testing.T, test func(r *rig)) {
	t.Helper()
	run(t, shared(), test)
}

// shared is a library for the tests that change nothing in it; the others use
// ownLibrary.
var shared = sync.OnceValue(func() *library.Library { return makeLibrary(shareDir) })

var shareDir string

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	var err error
	if shareDir, err = os.MkdirTemp("", "core"); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(shareDir)
	os.Exit(code)
}

func makeLibrary(dir string) *library.Library {
	for _, id := range []string{"one", "two", "three", "four"} {
		if err := os.WriteFile(filepath.Join(dir, id+".yaml"), testRecipe(id).YAML(), 0o600); err != nil {
			panic(err)
		}
	}
	lib, err := library.Open(dir)
	if err != nil {
		panic(err)
	}
	return lib
}

func run(t *testing.T, lib *library.Library, test func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := &rig{T: t, lib: lib, path: filepath.Join(t.TempDir(), "state.json"), stop: func() {}}
		r.clock = fakemachine.NewClock(began, synctest.Wait)
		r.wall = &wallClock{Clock: r.clock}
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.m.StartInAuto()
		r.tr = &transport{Machine: r.m}
		defer func() { r.stop() }()
		r.boot()
		test(r)
	})
}

// connected is service with the link up.
func connected(t *testing.T, test func(r *rig)) {
	t.Helper()
	service(t, func(r *rig) {
		r.connect()
		test(r)
	})
}

// ownLibrary is connected with a library that the test may change.
func ownLibrary(t *testing.T, test func(r *rig)) {
	t.Helper()
	run(t, makeLibrary(t.TempDir()), func(r *rig) {
		r.connect()
		test(r)
	})
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testRecipe(name string) recipe.Recipe {
	return recipe.Recipe{Name: name, DoseG: 15, Grind: 60, RPM: 120, Pours: []recipe.Pour{
		{VolumeML: 50, TempC: 92, Pattern: recipe.Spiral, Agitate: true, PauseS: 45, FlowRate: 3},
		{VolumeML: 190, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3},
	}}
}

// boot starts the service, stopping the one before it as a restart does.
func (r *rig) boot() {
	r.Helper()
	r.stop()
	r.stop = func() {}
	o := link.NewOwner(r.tr, r.wall)
	s, err := New(r.lib, o, r.path, r.wall)
	must(r.T, err)
	r.o, r.s = o, s
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { o.Run(ctx); close(ended) }()
	r.stop = func() {
		closed := make(chan struct{})
		go func() { s.Close(); close(closed) }()
		r.until(closed, time.Minute)
		cancel()
		<-ended
	}
	synctest.Wait()
}

// play brings the machine to life until the service is stopped.
func (r *rig) play() {
	ctx, cancel := context.WithCancel(context.Background())
	played := make(chan struct{})
	go func() { r.m.Run(ctx); close(played) }()
	stop := r.stop
	r.stop = func() { stop(); cancel(); <-played }
	synctest.Wait()
}

func (r *rig) connect() {
	r.Helper()
	r.clock.Advance(3 * time.Second)
	if st := r.o.Status(); st.Link != link.Connected {
		r.Fatalf("link = %v", st.Link)
	}
}

// until moves the clock on until c is closed.
func (r *rig) until(c <-chan struct{}, limit time.Duration) {
	r.Helper()
	for end := r.clock.Now().Add(limit); ; r.clock.Advance(100 * time.Millisecond) {
		synctest.Wait()
		select {
		case <-c:
			return
		default:
		}
		if !r.clock.Now().Before(end) {
			r.Fatalf("still running after %v", limit)
		}
	}
}

type call struct {
	r    *rig
	err  error
	done chan struct{}
}

func (r *rig) begin(f func() error) *call {
	c := &call{r: r, done: make(chan struct{})}
	go func() { c.err = f(); close(c.done) }()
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

// wait runs the call to its end.
func (c *call) wait() error {
	c.r.Helper()
	c.r.until(c.done, time.Minute)
	return c.err
}

func (c *call) want(target error) {
	c.r.Helper()
	wantErr(c.r.T, c.wait(), target)
}

func wantErr(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
	if err != nil && err.Error() == "" {
		t.Fatal("the error has no text")
	}
}

func (r *rig) token(id string) string {
	r.Helper()
	token, err := r.s.BrewToken(id)
	must(r.T, err)
	return token
}

func (r *rig) brew(id string) *call {
	r.Helper()
	token := r.token(id)
	return r.begin(func() error { return r.s.Brew(context.Background(), id, token, true, "owner") })
}

func (r *rig) cancel() *call {
	return r.begin(func() error { return r.s.Cancel(context.Background()) })
}

func (r *rig) put(a, b, c string) *call {
	return r.begin(func() error { return r.s.PutOnDial(context.Background(), [3]string{a, b, c}, "owner") })
}

// codes are the commands the machine received, from the nth on.
func (r *rig) codes(from int) (codes []uint16) {
	for _, f := range r.m.Frames()[from:] {
		d, err := protocol.Decode(f.Frame)
		must(r.T, err)
		codes = append(codes, d.Cmd)
	}
	return codes
}

func count(codes []uint16, cmd uint16) (n int) {
	for _, c := range codes {
		if c == cmd {
			n++
		}
	}
	return n
}

// wantSent checks how many commits, starts and cancels the machine received.
func (r *rig) wantSent(commits, starts, cancels int) {
	r.Helper()
	synctest.Wait()
	all := r.codes(0)
	if a, b, c := count(all, cmdCommit), count(all, cmdStart), count(all, cmdCancel); a != commits || b != starts || c != cancels {
		r.Fatalf("machine received %d commits, %d starts, %d cancels, want %d, %d, %d (%#04x)", a, b, c, commits, starts, cancels, all)
	}
}

func (r *rig) wantState(want protocol.State) {
	r.Helper()
	synctest.Wait()
	if got := r.o.Status().Machine.State; got != want {
		r.Fatalf("machine state = %v, want %v", got, want)
	}
}

func (r *rig) wantOutcome(want Outcome) Activity {
	r.Helper()
	synctest.Wait()
	a, ok := r.s.Activity()
	if !ok || a.Outcome != want {
		r.Fatalf("activity = %+v, %v, want outcome %q", a, ok, want)
	}
	if a.Outcome == Running != a.Ended.IsZero() {
		r.Fatalf("activity ended at %v with outcome %q", a.Ended, a.Outcome)
	}
	return a
}

func (r *rig) filter(f func([]byte) [][]byte) {
	r.tr.mu.Lock()
	defer r.tr.mu.Unlock()
	r.tr.filter = f
}

// silentAboutItsState connects to a machine that does not say how it is.
func (r *rig) silentAboutItsState() {
	r.Helper()
	r.set(func(b *fakemachine.Behavior) { b.NoStateReport, b.ShortAck = true, true })
	r.m.DropLink()
	r.clock.Advance(time.Second)
	r.connect()
	r.wantState(protocol.Unknown)
}

// setState has the machine report a state, and waits until that is known.
func (r *rig) setState(code byte) {
	synctest.Wait()
	r.m.SetState(code)
	synctest.Wait()
}

func (r *rig) set(change func(*fakemachine.Behavior)) { r.m.Set(change) }

func commitWaits(b *fakemachine.Behavior) { b.CommitWaits = true }
