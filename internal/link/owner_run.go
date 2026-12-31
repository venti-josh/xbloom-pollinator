package link

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// phase is what the transport is being asked to do.
type phase int

const (
	resting       phase = iota // no connection; perhaps pausing before the next try
	connecting                 // Connect is running
	up                         // connected; at first in the handshake
	disconnecting              // Disconnect is running
)

// runner is the state of Run, touched by its goroutine only. That goroutine
// never blocks: the transport's calls run in goroutines of their own, one of
// each kind at most, and report on a channel.
type runner struct {
	*Owner
	phase    phase
	want     want
	quitting bool
	letGo    bool // Disconnect has succeeded since the last attempt
	gaveUp   bool // Disconnect has failed while quitting
	held     bool // Disconnect has failed, and not succeeded since
	useless  bool // Disconnect is running because the connection was of no use

	connected     chan error // from Connect
	cancelConnect context.CancelFunc
	calledOff     bool       // Connect was cancelled for a release
	disconnected  chan error // from Disconnect
	notifications <-chan []byte

	active *request
	queue  []*request

	wrote   chan error // from Write; nil when none is running
	writing *request   // whose frame that is; it may have ended since
	graced  bool       // Disconnect was given time to bring it back

	loads  bool // a recipe has been sent on this connection
	stated bool // the machine has reported its state on this connection

	pause time.Duration // the latest between attempts

	retry, untilAlarm, connectAlarm alarm
	writeAlarm, gap, deadline       alarm
	weightAlarm, quitAlarm          alarm
	// busy is on from the beginning of the first Connect or Disconnect that
	// found the transport unable to finish something, until something finishes.
	// Release and Acquire do not touch it.
	busy       alarm
	busyByThis bool // the present call switched it on

	weighed bool // weights not published yet

	// The note to leave if the link goes now: by the machine's last state, and
	// by a frame sent that it has not answered with one.
	stateNote, sentNote string
	priorNote           string // sentNote before the frame being written
	lostNote, heldNote  string // the parts of Status.Note
}

// Run keeps the link until ctx ends. Then it disconnects and returns, with
// nothing left running, and gives nil. If the Bluetooth stack hangs it gives
// ErrStuck, with NoteStuck in the status: the process has to exit and be
// started again. Call it once.
func (o *Owner) Run(ctx context.Context) error {
	r := &runner{Owner: o}
	for _, a := range []*alarm{&r.retry, &r.untilAlarm, &r.connectAlarm, &r.writeAlarm, &r.gap, &r.deadline, &r.weightAlarm, &r.quitAlarm, &r.busy} {
		a.clock = o.clock
		defer a.stop()
	}
	defer func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		for c := range o.subscribers {
			o.cut(c)
		}
		o.subscribers = nil
		for c := range o.listeners {
			close(c)
		}
		o.listeners = nil
		close(o.stopped)
	}()

	for {
		if ctx.Err() != nil && !r.quitting {
			r.quitting = true
			r.retry.stop()
			r.quitAlarm.set(quitLimit)
		}
		if r.steer(ctx) {
			return nil
		}
		r.pump()

		quit := ctx.Done()
		if r.quitting {
			quit = nil
		}
		select {
		case <-quit:
		case <-o.wake:
		case err := <-r.connected:
			r.onConnected(err)
		case err := <-r.disconnected:
			r.onDisconnected(err)
		case b, open := <-r.notifications:
			if open {
				r.onPacket(b)
			} else {
				r.lost()
			}
		case err := <-r.wrote:
			r.onWrote(err)
		case q := <-o.sends:
			if r.phase == up && o.Status().Link == Connected {
				r.queue = append(r.queue, q)
			} else {
				q.end(protocol.Event{}, ErrNotConnected)
			}
		case q := <-o.cancels:
			r.drop(q)
		case <-r.retry.C():
			r.retry.stop()
		case <-r.untilAlarm.C():
			r.untilAlarm.stop()
		case <-r.connectAlarm.C():
			r.connectAlarm.stop()
			r.cancelConnect()
		case <-r.writeAlarm.C():
			r.writeAlarm.stop()
			switch {
			case r.phase == up:
				// Disconnecting may bring it back.
				r.hangUp(errors.New("a write did not finish"))
			case r.phase == disconnecting && !r.graced:
				// onDisconnected sets the alarm again.
			default:
				return r.stuck("write")
			}
		case <-r.busy.C():
			return r.stuck("connection attempt or teardown")
		case <-r.quitAlarm.C():
			return r.stuck("last call")
		case <-r.gap.C():
			r.gap.stop()
		case <-r.deadline.C():
			r.deadline.stop()
			// The answer may be here already, not read yet.
			if r.drain() && !r.active.matched {
				r.finish(ErrTimeout)
			}
		case <-r.weightAlarm.C():
			r.weightAlarm.stop()
			r.publish()
		}
	}
}

// steer starts whatever leads from the present phase to what is wanted. It
// reports true when Run is over.
func (r *runner) steer(ctx context.Context) bool {
	w := r.wanted()
	if w.asked != r.want.asked { // start afresh, without the old pause
		r.retry.stop()
		r.pause, r.useless = 0, false
	}
	r.want = w
	if r.quitting {
		w = want{released: true}
	}
	if w.released {
		r.untilAlarm.stop()
		if !w.until.IsZero() {
			r.untilAlarm.set(min(w.until.Sub(r.clock.Now()), releaseCheck))
		}
		if r.phase == connecting {
			r.calledOff = true
			r.cancelConnect() // Disconnect follows when Connect has returned
		}
		if r.phase == up {
			r.abandon(Releasing)
			r.disconnect()
		}
		if r.phase == resting && !r.letGo && !r.gaveUp && !r.retry.on() {
			r.disconnect()
		}
		r.update(func(s *Status) {
			s.Link, s.ReleasedUntil = Releasing, w.until
			if r.phase == resting && r.letGo {
				s.Link = Released
			}
			s.Note = r.note()
		})
		return r.quitting && r.phase == resting && (r.letGo || r.gaveUp) && r.wrote == nil
	}

	r.untilAlarm.stop()
	r.heldNote = ""
	r.update(func(s *Status) {
		if s.Link == Released || s.Link == Releasing {
			s.Link = Connecting
		}
		s.ReleasedUntil, s.Note = time.Time{}, r.note()
	})
	// An old write that is still going must not land on a new connection.
	if r.phase == resting && !r.retry.on() && r.wrote == nil {
		r.connect(ctx)
	}
	return false
}

// stuck reports a call that never came back, which only a restart can clear.
func (r *runner) stuck(call string) error {
	if r.phase == connecting {
		r.cancelConnect()
	}
	r.log.Error("link: Bluetooth is stuck; the process must restart", "unfinished", call)
	r.update(func(s *Status) {
		if s.Link == Connecting {
			s.Link = MachineOff
		}
		s.Note = NoteStuck
	})
	return ErrStuck
}

func (r *runner) note() string {
	if r.heldNote != "" {
		return r.heldNote
	}
	return r.lostNote
}

// calling notes that Connect or Disconnect begins, and called what it said
// about whether the transport finishes what it starts. If that is unclear, a
// wait that began with an earlier call goes on.
func (r *runner) calling() {
	r.busyByThis = !r.busy.on()
	if r.busyByThis {
		r.busy.set(busyLimit)
	}
}

type outcome int

const (
	finished outcome = iota
	unfinished
	unclear
)

func (r *runner) called(o outcome) {
	if o == finished || o == unclear && r.busyByThis {
		r.busy.stop()
	}
}

func (r *runner) connect(ctx context.Context) {
	r.phase, r.letGo, r.calledOff = connecting, false, false
	ctx, r.cancelConnect = context.WithCancel(ctx)
	r.connectAlarm.set(connectLimit)
	r.calling()
	result := make(chan error, 1)
	r.connected = result
	go func() { result <- r.transport.Connect(ctx) }()
}

func (r *runner) disconnect() {
	r.phase = disconnecting
	r.calling()
	result := make(chan error, 1)
	r.disconnected = result
	go func() { result <- r.transport.Disconnect() }()
}

func (r *runner) onConnected(err error) {
	r.connected = nil
	r.cancelConnect()
	r.connectAlarm.stop()
	switch {
	case errors.Is(err, ErrBusy):
		r.called(unfinished)
	case r.calledOff && (err == context.Canceled || errors.Is(err, ErrDisconnected)):
		r.called(unclear) // it may not have begun, or not have ended
	default:
		// This attempt could begin, so whatever was running before is over. If
		// it has not ended itself, the next call will find the transport busy.
		r.called(finished)
	}
	if err != nil {
		r.phase = resting
		if !r.calledOff {
			r.failed(err)
		}
		return
	}
	r.phase, r.notifications = up, r.transport.Notifications()
	r.loads, r.stated = false, false
	// The pauses of docs/protocol.md, "Loading a recipe". The second is kept
	// even if the machine answers sooner, so that whatever is sent first on a
	// new connection is not rushed.
	r.active = newRequest(context.Background(), []protocol.Step{
		{Frame: protocol.SessionStart(), Wait: 500 * time.Millisecond},
		{Frame: protocol.StatusQuery(), Wait: 2 * time.Second},
	}, func(protocol.Event) bool { return true }, answerLimit)
	r.active.handshake = true
}

// failed records an attempt that did not lead to a connection.
func (r *runner) failed(err error) {
	if r.want.released || r.quitting {
		return
	}
	if r.Status().Link != MachineOff {
		r.log.Info("link", "state", MachineOff.String(), "reason", privateError{err})
	}
	r.update(func(s *Status) { s.Link = MachineOff })
	if errors.Is(err, ErrBusy) {
		// Nothing went out over the air, and the sooner the next attempt can
		// begin, the sooner it is known that the last one has ended.
		r.retry.set(firstPause)
		return
	}
	r.tryLater()
}

func (r *runner) tryLater() {
	r.pause = min(max(2*r.pause, firstPause), longestPause)
	r.retry.set(r.pause)
}

func (r *runner) onDisconnected(err error) {
	r.phase, r.disconnected = resting, nil
	switch {
	case err == nil:
		r.called(finished)
	case errors.Is(err, ErrTeardownTimeout):
		r.called(unfinished)
	default:
		r.called(unclear) // the teardown ended, and the machine is still there
	}
	useless := r.useless
	r.letGo, r.useless = err == nil, false
	if r.letGo {
		r.heldNote = ""
	} else if !r.held {
		r.log.Warn("link: could not disconnect", "reason", privateError{err})
	}
	r.held = !r.letGo
	if r.wrote != nil && !r.graced {
		r.graced = true
		r.writeAlarm.set(writeLimit)
	}
	switch {
	case r.quitting:
		r.gaveUp = err != nil
	case r.want.released && err != nil:
		r.heldNote = NoteHeld
		r.tryLater()
	case !r.want.released && (err != nil || useless):
		r.tryLater()
	}
}

// abandon forgets the connection and everything that was to be sent on it. The
// status changes in one step, and before any Send returns.
func (r *runner) abandon(next LinkState) {
	r.tell(Heard{Lost: true})
	r.update(func(s *Status) {
		s.Link, s.Machine, s.StateInferred, s.RestedFrom, s.Note = next, protocol.Event{}, false, protocol.Unknown, r.note()
	})
	if r.active != nil {
		r.active.end(protocol.Event{}, ErrLinkLost)
	}
	for _, q := range r.queue {
		q.end(protocol.Event{}, ErrLinkLost)
	}
	r.active, r.queue, r.notifications = nil, nil, nil
	r.gap.stop()
	r.deadline.stop()
	r.weightAlarm.stop()
	r.weighed = false
	r.stateNote, r.sentNote = "", ""
}

// remember keeps the note if the link has gone at a bad moment.
func (r *runner) remember() {
	if r.stateNote != "" {
		r.lostNote = r.stateNote
	} else if r.sentNote != "" {
		r.lostNote = r.sentNote
	}
}

// lost handles a connection that has gone by itself.
func (r *runner) lost() {
	r.phase = resting
	r.remember()
	if was := r.Status().Link; was == Connected {
		r.abandon(Connecting)
	} else {
		r.abandon(was)
		r.failed(errors.New("the link dropped before the machine answered"))
	}
}

// hangUp gives up a connection that is there but of no use.
func (r *runner) hangUp(reason error) {
	if r.Status().Link != MachineOff {
		r.log.Info("link", "state", MachineOff.String(), "reason", privateError{reason})
	}
	r.remember()
	r.abandon(MachineOff)
	r.disconnect()
	r.useless = true
}

func (r *runner) onPacket(b []byte) {
	for _, frame := range protocol.Split(b) {
		if e, ok := protocol.ParseNotification(frame); ok {
			h := Heard{Event: e}
			if e.Kind == protocol.KindOther {
				h.Data = protocol.ShortData(frame)
			}
			r.tell(h)
			r.onEvent(e)
		}
	}
}

func (r *runner) onEvent(e protocol.Event) {
	was := r.Status().Machine.State
	if e.Kind == protocol.KindCupWeight && was == protocol.Asleep {
		return // it is frozen, whatever is on the scale
	}
	if e.Cmd == cmdAwake && was != protocol.Asleep {
		// It also comes after a connection. It says nothing of what the machine is
		// doing, so it must not hide that, nor count as a report.
		e = withoutState(e)
		e.Kind = protocol.KindOther
	}
	if e.HasState {
		// The machine shows Loading for a moment after a connection. With no
		// recipe sent it is not a load, and nobody is told.
		unasked := e.State == protocol.Loading && !r.loads
		switch {
		case e.Kind == protocol.KindState && unasked:
			return
		case e.Kind == protocol.KindState:
			r.stated = true
		case unasked || r.stated && !(rests(was) && busy(e.State)):
			// An acknowledgement, whose state counts only for want of a report:
			// a machine that was left armed sends none after a connection. The last
			// report of one that rested says as little, but that it is ready again
			// it has to report itself.
			e = withoutState(e)
		}
	}
	if e.HasState {
		r.onState(e.State)
	}
	weighed := r.update(func(s *Status) {
		if e.HasState {
			switch {
			case !rests(e.State):
				s.RestedFrom = protocol.Unknown
			case !rests(was) && !s.StateInferred:
				s.RestedFrom = was
			}
			s.Machine.State, s.Machine.Raw, s.Machine.ErrorCode = e.State, e.Raw, e.ErrorCode
			s.StateInferred = e.Kind != protocol.KindState
			if e.State == protocol.Asleep {
				s.Machine.CoffeeG = 0 // it may have frozen before the machine said so
			}
			if e.Kind == protocol.KindState && r.lostNote == NoteBrew && atRest(e.State) {
				r.lostNote = "" // that brew is over
				s.Note = r.note()
			}
		}
		switch e.Kind {
		case protocol.KindWaterWeight:
			s.Machine.WaterG = e.WaterG
		case protocol.KindCupWeight:
			s.Machine.CoffeeG = e.CoffeeG
		case protocol.KindMachineInfo:
			if e.Firmware != "" {
				s.Machine.Firmware = e.Firmware
			}
		}
	})
	if weighed {
		r.weighed = true
		if !r.weightAlarm.on() {
			r.publish()
		}
	}
	// Every load sends the handshake again, and the answer can say Armed about
	// the recipe before it. So no wait ever sees a state that is not a report.
	if e.Kind != protocol.KindState {
		e = withoutState(e)
	}
	// The one place where wait is asked. The request ends in pump, when its
	// frames are out.
	if q := r.active; q != nil && q.wait != nil && !q.matched && q.wait(e) {
		q.matched, q.event = true, e
	}
}

func withoutState(e protocol.Event) protocol.Event {
	e.HasState, e.State, e.Raw, e.ErrorCode = false, protocol.Unknown, 0, 0
	return e
}

// publish passes on new weights, and holds back the next for a moment. It goes
// on for as long as a subscriber that was behind has not had the last ones.
func (r *runner) publish() {
	if r.weighed || r.behind() {
		r.publishWeights(r.weighed)
		r.weighed = false
		r.weightAlarm.set(weightInterval)
	}
}

func (r *runner) onState(s protocol.State) {
	switch s {
	case protocol.AwaitingConfirm, protocol.Brewing:
		r.stateNote = NoteBrew
	case protocol.SavingPresets:
		r.stateNote = NotePresets
	default:
		r.stateNote = ""
	}
	// A state from just before the frame does not answer it.
	if !(r.sentNote == NoteBrew && s == protocol.Armed || r.sentNote == NotePresets && (s == protocol.Idle || s == protocol.AutoSelector)) {
		r.sentNote, r.priorNote = "", ""
	}
}

// atRest is a state in which a brew is over.
func atRest(s protocol.State) bool {
	return s == protocol.Done || s == protocol.Idle || s == protocol.AutoSelector || rests(s)
}

// rests is a machine that was left alone, and has to be woken.
func rests(s protocol.State) bool { return s == protocol.Resting || s == protocol.Asleep }

// busy is a state other than rest, for a machine that is asked as it wakes. The
// Loading that it shows then is none.
func busy(s protocol.State) bool {
	return s != protocol.Idle && s != protocol.AutoSelector && s != protocol.Loading && !rests(s)
}

// Codes from docs/protocol.md, "Commands".
const (
	cmdRecipe        = 0x1F41
	cmdRecipeNoGrind = 0x1F44
	cmdCommit        = 0x1F42
	cmdPreset        = 0x2CF6
	cmdAwake         = 0x1F4B // a notification
)

// sending takes note of what a frame about to be written may lead to.
func (r *runner) sending(frame []byte) {
	r.priorNote = r.sentNote
	f, err := protocol.Decode(frame)
	if err != nil {
		return
	}
	switch f.Cmd {
	case cmdRecipe, cmdRecipeNoGrind:
		r.loads = true
	case cmdCommit:
		r.sentNote = NoteBrew
	case cmdPreset:
		r.sentNote = NotePresets
	}
}

// drain handles the notifications that have arrived, and reports false if the
// connection has ended; Run finds that out for itself next.
func (r *runner) drain() bool {
	for {
		select {
		case b, open := <-r.notifications:
			if !open {
				return false
			}
			r.onPacket(b)
		default:
			return true
		}
	}
}

// pump takes the active request as far as it can go without waiting.
func (r *runner) pump() {
	for r.phase == up {
		if r.active == nil {
			// What came before a request's turn is not for it.
			if len(r.queue) == 0 || !r.drain() {
				return
			}
			r.active, r.queue = r.queue[0], r.queue[1:]
		}
		q := r.active
		switch {
		case q.caller.Err() != nil:
			r.finish(q.caller.Err())
		case r.wrote != nil || r.gap.on():
			return
		case q.next < len(q.steps):
			if r.drain() {
				r.write(q)
			}
			return
		case q.wait == nil || q.matched:
			r.finish(nil)
		case !q.timing:
			q.timing = true
			r.deadline.set(q.timeout)
			return
		default:
			return
		}
	}
}

func (r *runner) write(q *request) {
	frame := q.steps[q.next].Frame
	q.next++
	r.sending(frame)
	r.graced = false
	result := make(chan error, 1)
	r.wrote, r.writing = result, q
	r.writeAlarm.set(writeLimit)
	go func() { result <- r.transport.Write(q.ctx, frame) }()
}

func (r *runner) onWrote(err error) {
	q := r.writing
	r.wrote, r.writing = nil, nil
	r.writeAlarm.stop()
	if err != nil && r.phase == up {
		r.sentNote = r.priorNote // it did not go out
	}
	if r.phase != up || q != r.active {
		return
	}
	switch {
	case err == nil:
		if wait := q.steps[q.next-1].Wait; wait > 0 {
			r.gap.set(wait)
		}
		if q.next == len(q.steps) && q.wait != nil {
			q.timing = true
			r.deadline.set(q.timeout)
		}
	case errors.Is(err, ErrNotConnected):
		// The transport knows before the notifications have ended.
		r.drain()
		r.lost()
	case q.caller.Err() != nil:
		r.finish(q.caller.Err())
	default:
		r.finish(fmt.Errorf("link: frame %d of %d was not sent: %w", q.next, len(q.steps), privateError{err}))
	}
}

// drop ends a request whose context has ended.
func (r *runner) drop(q *request) {
	if q == r.active {
		r.finish(q.caller.Err())
		return
	}
	for i := range r.queue {
		if r.queue[i] == q {
			r.queue = append(r.queue[:i:i], r.queue[i+1:]...)
			q.end(protocol.Event{}, q.caller.Err())
			return
		}
	}
}

// finish ends the active request.
func (r *runner) finish(err error) {
	q := r.active
	r.active = nil
	r.gap.stop()
	r.deadline.stop()
	switch {
	case !q.handshake && err == nil:
		r.lostNote = ""
		r.update(func(s *Status) { s.Note = r.note() })
	case q.handshake && err == nil:
		r.pause = 0
		r.update(func(s *Status) { s.Link = Connected })
	case q.handshake:
		r.hangUp(err)
	}
	if err == nil {
		q.end(q.event, nil)
	} else {
		q.end(protocol.Event{}, err)
	}
}

func (q *request) end(e protocol.Event, err error) {
	q.event, q.err = e, err
	q.cancel()
	close(q.done)
}
