package link

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

var (
	// ErrTimeout is returned by Send when the event it waits for did not come.
	ErrTimeout = errors.New("link: the machine did not answer in time")
	// ErrLinkLost is returned by Send when the link went, or was released,
	// during the call. Frames may have reached the machine.
	ErrLinkLost = errors.New("link: lost the link to the machine")
	// ErrStuck is returned by Run when a call to the Bluetooth stack never came
	// back: a write, a connection attempt or a teardown. It cannot be taken
	// back, and nothing new may begin beside it, so the only way on is to
	// restart the process.
	ErrStuck = errors.New("link: the Bluetooth stack is stuck; the process must restart")
)

// LinkState is how the link to the machine stands.
type LinkState int

const (
	Connecting LinkState = iota // the first attempt, or the first after a drop
	Connected                   // the machine has answered on this connection
	MachineOff                  // an attempt failed; still trying
	Released                    // let go, so that something else can connect
	Releasing                   // letting go, not confirmed yet
)

func (s LinkState) String() string {
	switch s {
	case Connecting:
		return "connecting"
	case Connected:
		return "connected"
	case MachineOff:
		return "machine off"
	case Released:
		return "released"
	case Releasing:
		return "releasing"
	}
	return fmt.Sprintf("LinkState(%d)", int(s))
}

// What Status.Note can say.
const (
	NoteBrew    = "Link lost during brew"
	NotePresets = "Link lost while saving presets"
	NoteHeld    = "Could not let go of the machine yet, still trying"
	NoteStuck   = "Bluetooth is stuck; restarting the service"
)

// Status is what is known about the link and the machine.
type Status struct {
	Link LinkState
	// Machine is everything the machine has said on this connection, put
	// together: State, Raw, ErrorCode, WaterG, CoffeeG and Firmware. Kind, Cmd
	// and HasState are not used. Until the machine reports a state, the one in
	// its answer to the handshake is taken. Without either, and with no
	// connection, the state is Unknown. While it is Asleep the machine sends a
	// frozen cup weight, which is left out.
	Machine protocol.Event
	// StateInferred says that the machine's state was read from its answer to
	// the handshake, which is our reading of that answer, and that the machine
	// has not reported a state on this connection.
	StateInferred bool
	// RestedFrom is the last state the machine reported before it went to rest or
	// to sleep, while it does. It is Unknown if there was none on this connection.
	RestedFrom protocol.State
	Since      time.Time // when Link last changed
	// ReleasedUntil is when a release ends by itself, or zero.
	ReleasedUntil time.Time
	// Note is a sentence for the user, or "". After a link lost at a bad moment
	// it stays until a Send succeeds. NoteBrew also goes when the machine reports
	// that it is done or at rest; whether that is to be believed so soon after a
	// lost link is not for this package to say.
	Note string
}

// Doing is what the machine is doing, as far as that is known. One that rests or
// sleeps says nothing about it: unless it was done or at rest before, a recipe
// may still be loaded, or a brew stopped halfway, and then it is Unknown.
func (s Status) Doing() protocol.State {
	if rests(s.Machine.State) {
		switch s.RestedFrom {
		case protocol.Idle, protocol.AutoSelector, protocol.Done:
		default:
			return protocol.Unknown
		}
	}
	return s.Machine.State
}

const (
	connectLimit = 30 * time.Second // for one attempt, scan included
	writeLimit   = 10 * time.Second // after this the link is taken for lost
	answerLimit  = 10 * time.Second // for the first notification
	// How long the transport may go on without finishing an attempt or a
	// teardown. A slow one has to have time: link/ble resets a stuck connection
	// after 15 s and waits 30 s for a teardown, an attempt here gets 30 s, and
	// two of those can follow each other. This is about twice that, so that a
	// restart is not the answer to something that was about to end.
	busyLimit = 2 * time.Minute
	// The same when Run is to end. It covers a teardown's 30 s and stays under
	// the 90 s after which systemd kills a service that is stopping.
	quitLimit      = 45 * time.Second
	firstPause     = time.Second // between attempts, doubling
	longestPause   = time.Minute
	releaseCheck   = time.Minute // the wall clock may be set during a release
	weightInterval = 250 * time.Millisecond

	// How many updates a subscriber may be behind.
	subscriberBuffer = 64
)

// Owner owns the link: it connects, keeps connecting, and is the only thing
// that writes to the machine. All methods may be called from any goroutine.
type Owner struct {
	transport Transport
	clock     Clock
	log       *slog.Logger

	sends   chan *request
	cancels chan *request
	wake    chan struct{} // want has changed
	stopped chan struct{} // closed when Run is over

	mu          sync.Mutex
	status      Status
	want        want
	subscribers map[chan Status]bool // whether the last weights are owed; nil when Run is over
	listeners   map[chan Heard]*int  // how many each has missed; nil when Run is over
}

// want is what Release and Acquire asked for last.
type want struct {
	released bool
	until    time.Time
	asked    uint64 // goes up with each call
}

// NewOwner returns an owner that does nothing until Run. It logs to
// slog.Default().
func NewOwner(t Transport, clock Clock) *Owner {
	return &Owner{
		transport:   t,
		clock:       clock,
		log:         slog.Default(),
		sends:       make(chan *request),
		cancels:     make(chan *request),
		wake:        make(chan struct{}, 1),
		stopped:     make(chan struct{}),
		status:      Status{Since: clock.Now()},
		subscribers: map[chan Status]bool{},
		listeners:   map[chan Heard]*int{},
	}
}

// Status returns what is known now, with the latest weights.
func (o *Owner) Status() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.status
}

// Subscribe returns a channel that gives the current status and then each new
// one, and a function that ends the subscription.
//
// Every change of anything but the weights arrives, in order, with none left
// out. Weights alone come a few times a second; a subscriber that is behind gets
// only the latest, once it has caught up. One that falls too far behind has its channel closed instead
// of losing a change without knowing: a reader that sees the channel closed
// subscribes again. It is also closed by the returned function and when Run
// ends.
//
// Loading is shown only once a recipe has been sent on the connection, because
// the machine also shows it for a moment, by itself, after connecting.
//
// The order is the one in which the Bluetooth library hands notifications over.
// On Linux two that the machine sends in a burst can arrive swapped, so do not
// rely on one state being seen before another: Idle can come before
// PresetsSaved, and AwaitingConfirm after Brewing.
func (o *Owner) Subscribe() (<-chan Status, func()) {
	c := make(chan Status, subscriberBuffer)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.subscribers == nil {
		close(c)
		return c, func() {}
	}
	c <- o.status
	o.subscribers[c] = false
	return c, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.cut(c)
	}
}

// cut needs mu.
func (o *Owner) cut(c chan Status) {
	if _, ok := o.subscribers[c]; ok {
		delete(o.subscribers, c)
		close(c)
	}
}

// Heard is one thing the machine said, or that the link to it was lost.
type Heard struct {
	At    time.Time
	Event protocol.Event
	Data  string // of an event of KindOther; see protocol.ShortData
	Lost  bool   // the link has gone, and Event is empty
	// Missed is how many came before this one while the listener's channel was
	// full.
	Missed int
}

// Listen returns a channel that gives everything the machine says from now on, as
// it says it: also each weight, and the states that Status leaves out. It is for a
// record, and nothing may be decided by it. The owner never waits for a listener:
// what does not fit into a channel of this size is missed. The returned function
// ends it, and so does the end of Run; the channel is closed then.
func (o *Owner) Listen(size int) (<-chan Heard, func()) {
	c := make(chan Heard, size)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.listeners == nil {
		close(c)
		return c, func() {}
	}
	o.listeners[c] = new(int)
	return c, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if _, ok := o.listeners[c]; ok {
			delete(o.listeners, c)
			close(c)
		}
	}
}

func (o *Owner) tell(h Heard) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.listeners) == 0 {
		return
	}
	h.At = o.clock.Now()
	for c, missed := range o.listeners {
		h.Missed = *missed
		select {
		case c <- h:
			*missed = 0
		default:
			*missed++
		}
	}
}

// Send writes the frames in order, with the wait after each, and returns the
// first event for which wait is true. With a nil wait it returns once the last
// step's wait is over.
//
// wait sees each event from the moment this call has its turn, including those
// that come between two frames; the remaining frames are still written. A
// machine that was already armed can say so again during a load, so to know
// that the new recipe armed it, send the last step in a Send of its own.
// The state an acknowledgement can carry is taken out before wait sees it, so a
// state there is always one the machine reported.
// wait runs on the owner's goroutine: it must be quick and must not call Send.
// See Subscribe about events that arrive swapped.
//
// The timeout starts when the last frame has been written. One Send runs at a
// time and the others queue. Send returns promptly when ctx ends, and writes
// nothing after it has returned; a frame that was being written then still
// counts as sent.
//
// It never retries. Errors: ErrNotConnected if nothing was sent for want of a
// connection, ErrLinkLost, ErrTimeout, the context's, or a failed write's,
// after which no more frames were written. After any but ErrNotConnected the
// machine may have received frames.
func (o *Owner) Send(ctx context.Context, steps []protocol.Step, wait func(protocol.Event) bool, timeout time.Duration) (protocol.Event, error) {
	if err := ctx.Err(); err != nil {
		return protocol.Event{}, err
	}
	if o.Status().Link != Connected {
		return protocol.Event{}, ErrNotConnected
	}
	r := newRequest(ctx, steps, wait, timeout)
	defer r.cancel()
	select {
	case o.sends <- r:
	case <-ctx.Done():
		return protocol.Event{}, ctx.Err()
	case <-o.stopped:
		return protocol.Event{}, ErrNotConnected
	}
	// From here the owner decides how it ends, so that it cannot go on writing
	// for a call that has returned.
	select {
	case <-r.done:
	case <-ctx.Done():
		select {
		case o.cancels <- r:
			<-r.done
		case <-r.done:
		}
	}
	return r.event, r.err
}

// Release lets go of the machine and stays away until the given time, or until
// Acquire if that is zero. It returns at once: Status says Released when the
// connection is known to be gone. It ends a Send that is running, and does not
// ask whether the machine is brewing.
func (o *Owner) Release(until time.Time) { o.ask(true, until) }

// Acquire ends a release. If the owner is already trying to connect, it tries
// again now.
func (o *Owner) Acquire() { o.ask(false, time.Time{}) }

func (o *Owner) ask(released bool, until time.Time) {
	o.mu.Lock()
	o.want = want{released, until, o.want.asked + 1}
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// wanted returns the latest wish, ending a release whose time has come.
func (o *Owner) wanted() want {
	o.mu.Lock()
	defer o.mu.Unlock()
	if w := &o.want; w.released && !w.until.IsZero() && !o.clock.Now().Before(w.until) {
		*w = want{asked: w.asked + 1}
	}
	return o.want
}

// update changes the status and tells the subscribers, unless only the weights
// changed: then it reports true, and the caller decides when to.
func (o *Owner) update(change func(*Status)) (weighed bool) {
	o.mu.Lock()
	before := o.status
	change(&o.status)
	if o.status.Link != before.Link {
		o.status.Since = o.clock.Now()
	}
	after := o.status
	weighed = after.Machine.WaterG != before.Machine.WaterG || after.Machine.CoffeeG != before.Machine.CoffeeG
	before.Machine.WaterG, before.Machine.CoffeeG = after.Machine.WaterG, after.Machine.CoffeeG
	changed := after != before
	if changed {
		for c := range o.subscribers {
			select {
			case c <- after:
				o.subscribers[c] = false
			default:
				o.cut(c)
			}
		}
	}
	o.mu.Unlock()

	if after.Link != before.Link && after.Link != MachineOff { // that is logged with its reason
		o.log.Info("link", "state", after.Link.String())
	}
	if after.Machine.State != before.Machine.State && after.Machine.Raw != 0 {
		o.log.Info("machine", "code", fmt.Sprintf("%#02x", after.Machine.Raw))
	}
	return weighed && !changed
}

// publishWeights sends the status to the subscribers that are keeping up. The
// others are owed it. If the weights are not new, only those are looked at.
func (o *Owner) publishWeights(isNew bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for c, owed := range o.subscribers {
		if !isNew && !owed {
			continue
		}
		if o.subscribers[c] = len(c) > 0; !o.subscribers[c] {
			c <- o.status // only the holder of mu sends, so there is room
		}
	}
}

// behind reports whether a subscriber is owed the last weights.
func (o *Owner) behind() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, owed := range o.subscribers {
		if owed {
			return true
		}
	}
	return false
}

// request is one call to Send, or the owner's own handshake.
type request struct {
	// caller is the context given to Send. Whether the call is still wanted is
	// read from it: ctx, made from it for the writes, can end a moment later.
	caller    context.Context
	ctx       context.Context
	cancel    context.CancelFunc
	steps     []protocol.Step
	wait      func(protocol.Event) bool
	timeout   time.Duration
	handshake bool

	next    int  // the next step to write
	timing  bool // the timeout has started
	matched bool

	// Set before done is closed.
	event protocol.Event
	err   error
	done  chan struct{}
}

func newRequest(ctx context.Context, steps []protocol.Step, wait func(protocol.Event) bool, timeout time.Duration) *request {
	r := &request{caller: ctx, wait: wait, timeout: timeout, done: make(chan struct{})}
	r.ctx, r.cancel = context.WithCancel(ctx)
	// A write may still be going when Send has returned.
	for _, s := range steps {
		r.steps = append(r.steps, protocol.Step{Frame: bytes.Clone(s.Frame), Wait: s.Wait})
	}
	return r
}

// address matches a Bluetooth address, also as BlueZ writes it in an object
// path, and the identifier macOS uses in its place.
var address = regexp.MustCompile(`(?i)[0-9a-f]{2}([:_-][0-9a-f]{2}){5}|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

// privateError is an error from the Bluetooth stack without the address that
// may be in its text.
type privateError struct{ err error }

func (e privateError) Error() string { return address.ReplaceAllString(e.err.Error(), "(address)") }
func (e privateError) Unwrap() error { return e.err }
