// Package fakemachine is a stand-in for the coffee machine: a link.Transport
// that takes the real frames and answers with the real notifications, as
// docs/protocol.md describes. Tests and cmd/demo run against it.
//
// Where the documentation does not say what the machine does, the fake takes
// the answer that is hardest on the caller, or does nothing. Those guesses:
//
//   - a refused load is acknowledged, shows Loading, sends code 8204 and goes
//     back to idle, never reaching Armed;
//   - a load that is rushed on a new connection is acknowledged and no more;
//   - start is not acknowledged, only acted on;
//   - start in any state but 0x1E or brewing, and commit in any state but
//     Armed, do nothing;
//   - cancel in a state with nothing to cancel is acknowledged and no more;
//   - a machine stuck saving presets stays so, whatever the mode or
//     connection, until it is given a new set beginning with slot A;
//   - a sleeping machine answers nothing but a session start, and a resting one
//     nothing but that, the handshake and cancel.
package fakemachine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// Codes, from docs/protocol.md. They are repeated here, not taken from package
// protocol, so that the fake checks that package and does not echo it.
const (
	sessionStart  = 0x1FA4
	statusQuery   = 0x1F56
	dose          = 0x1FA6
	cup           = 0x1FA8
	recipeGrind   = 0x1F41
	recipeNoGrind = 0x1F44
	commit        = 0x1F42
	startBrew     = 0x9E46
	cancelBrew    = 0x9E47
	preset        = 0x2CF6
	mode          = 0x2CF7

	machineState  = 0x1F57
	machineInfo   = 0x9E49
	waterWeight   = 0x9E4B
	cupWeight     = 0x5015
	invalidRecipe = 8204
	presetsStored = 0x2CF8 // only the low byte is documented
	awake         = 0x1F4B // also seen after a connection, from a machine that may have been awake
	asleep        = 0x1F49
)

// State codes.
const (
	idle     = 0x01
	resting  = 0x0A
	noWater  = 0x0C
	noBeans  = 0x0F
	pouring  = 0x10
	loading  = 0x1D
	confirm  = 0x1E
	armed    = 0x1F
	starting = 0x22
	pouringB = 0x23
	ready    = 0x24
	saved    = 0x25
	pouringC = 0x3B
	autoIdle = 0x41
	saving   = 0x43
	settle   = 2 * time.Second // after the handshake, before a load arms
	brewTime = 30 * time.Second

	// After a session start; see Behavior.SessionLoading.
	loadingAfter = 1300 * time.Millisecond
	restAfter    = 2250 * time.Millisecond

	maxGrind  = 80
	noGrind   = 0xFE
	fullPour  = 127
	pourBytes = 8

	frozenCup = 50 // grams, whatever is on the scale of a sleeping machine
)

// nap is how far a machine that was left alone has gone.
type nap int

const (
	up nap = iota
	dozing
	sleeping
)

// Behavior is what the machine does in the cases a test can choose. The zero
// value is a machine with water and beans on which commit alone starts the
// brew.
type Behavior struct {
	// CommitWaits makes commit stop in state 0x1E until start is sent.
	// Otherwise the machine passes through 0x1E and starts by itself.
	CommitWaits bool
	// CommitPause is how long it stays in 0x1E before starting by itself. Zero
	// is no time at all. Any other needs Run: without it the brew never starts.
	CommitPause time.Duration

	NoWater, NoBeans bool // commit is refused

	SwallowCommit, SwallowStart bool // received, with no effect and no answer

	NoStateReport bool // no state on connecting, nor after the handshake
	ShortAck      bool // the handshake's acknowledgement carries no data
	Mute          bool // nothing is sent at all
	Joined        bool // the answers to a frame come in one packet

	// SessionLoading makes a session start show 0x1D for a moment, although
	// nothing is loading, and then the resting state, as a real machine was seen
	// to do after connecting. That a session start alone causes it, on a
	// connection that is already there, has not been measured. It needs Run, and
	// comes at Run's next tick. LoadingAfter and RestAfter are counted from the
	// session start; zero is 1.3 s and 2.25 s. The two are only reports: what the
	// machine is doing goes on, and the resting state is sent even if a recipe
	// has been loaded meanwhile, which is a guess and the hardest on the caller.
	SessionLoading          bool
	LoadingAfter, RestAfter time.Duration

	// Nap is how long the machine is left alone before it rests, and then again
	// before it sleeps. The real one takes 5 minutes each. Zero is never. It
	// needs Run. A session start and the handshake wake it.
	Nap         time.Duration
	StaysAsleep bool // it acknowledges them and does not wake

	// BrewTime is how long a brew takes when Run plays it. Zero is 30 s.
	BrewTime time.Duration
}

// report is a state to be reported at a time.
type report struct {
	at      time.Time
	loading bool // otherwise the resting state
}

// Received is a frame the machine got.
type Received struct {
	At    time.Time
	Frame []byte
}

// Attempt is one call to Connect.
type Attempt struct{ Began, Ended time.Time }

// Machine is the fake. It implements link.Transport.
type Machine struct {
	clock  link.Clock
	report func(format string, args ...any)

	mu       sync.Mutex
	behavior Behavior
	off, app bool          // app: another device has the connection
	changed  chan struct{} // closed when off or app changes

	stream    *link.Stream // the latest connection's
	connected bool
	readyAt   time.Time // when a load can arm on this connection
	dropAfter int
	failWrite bool
	outbox    [][]byte
	unasked   []report // what Behavior.SessionLoading has yet to send

	state     byte
	nap       nap
	alone     time.Time // since when it has been left alone, or has rested
	auto      bool
	dose      int
	waterML   int // of the loaded recipe
	incoming  [3][]byte
	presets   [3][]byte
	brewDose  int
	brewSince time.Time // when it entered 0x1E or began brewing

	starts   int
	frames   []Received
	attempts []Attempt
}

// New returns a machine that is on, idle and in Pro mode. report is told of
// every frame the real machine could not make sense of; pass t.Errorf.
func New(clock link.Clock, report func(format string, args ...any)) *Machine {
	return &Machine{clock: clock, report: report, state: idle, alone: clock.Now(), changed: make(chan struct{})}
}

// Set changes the machine's behaviour from now on.
func (m *Machine) Set(change func(*Behavior)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(&m.behavior)
}

// StartInAuto puts an idle machine in Auto mode.
func (m *Machine) StartInAuto() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auto, m.state = true, autoIdle
}

// Auto reports whether the machine is in Auto mode.
func (m *Machine) Auto() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.auto
}

// PowerOff drops the link and forgets what was going on, except the presets and
// the mode.
func (m *Machine) PowerOff() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop()
	m.off, m.dose, m.waterML = true, 0, 0
	m.state, m.nap, m.alone = m.idle(), up, m.clock.Now()
	m.wake()
}

// Rest has the machine rest, as after some minutes alone. What it was doing goes
// on, and it says so when it is woken.
func (m *Machine) Rest() { m.lieDown(dozing) }

// Sleep has it sleep, as after some more.
func (m *Machine) Sleep() { m.lieDown(sleeping) }

func (m *Machine) lieDown(n nap) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setNap(n)
	m.flush()
}

// Junk sends what a sleeping machine now and then does: about 6 KB of packets
// that are no frames, the first with a header of length 0.
func (m *Machine) Junk() {
	m.mu.Lock()
	defer m.mu.Unlock()
	const packet, packets = 240, 25
	for i := range packets {
		b := make([]byte, packet)
		if i == 0 {
			copy(b, []byte{0x58, 0x02, 0x07, 0x57, 0x1F})
		} else {
			for j := range b {
				b[j] = byte(i*31 + j*j*7)
			}
		}
		m.outbox = append(m.outbox, b)
	}
	m.flush()
}

// PowerOn makes the machine connectable again.
func (m *Machine) PowerOn() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.off = false
	m.wake()
}

// HoldByApp has the official app take the machine's one connection, or give it
// back. It fails if the link is in use.
func (m *Machine) HoldByApp(hold bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hold && (m.connected || m.off) {
		return errors.New("fakemachine: the app cannot connect")
	}
	m.app = hold
	m.wake()
	return nil
}

// DropLink breaks the connection. What the machine was doing goes on.
func (m *Machine) DropLink() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop()
}

// DropAfter breaks the connection as the nth frame from now arrives. The
// machine acts on that frame, but nothing it answers gets out.
func (m *Machine) DropAfter(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropAfter = n
}

// FailNextWrite makes the next Write return an error, with nothing received.
func (m *Machine) FailNextWrite() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failWrite = true
}

// Presets returns the frames that wrote the stored presets, nil if none did.
func (m *Machine) Presets() [3][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.presets
}

// Starts counts the brews that began, whether commit or start began them.
func (m *Machine) Starts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts
}

// Brewing reports whether the machine grinds or pours, whatever it reports.
func (m *Machine) Brewing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.brewing()
}

// Frames returns every frame received, on any connection.
func (m *Machine) Frames() []Received {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.frames)
}

// Attempts returns the calls to Connect that have ended.
func (m *Machine) Attempts() []Attempt {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.attempts)
}

// SetState moves the machine to a state and reports it, as when a brew goes on
// (0x10, 0x24), the cup is lifted (0x01) or someone uses its buttons. It does
// not count as a start. Run goes on from there, as if the brew had just come to
// that state.
func (m *Machine) SetState(code byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.placeInBrew(code)
	m.setState(code)
	m.flush()
}

// Weigh reports the two weights.
func (m *Machine) Weigh(waterG, coffeeG float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.weigh(waterG, coffeeG)
	m.flush()
}

// Connect implements link.Transport. Like a scan, it goes on until the machine
// can be reached or ctx ends. The machine reports its state unasked; one at rest
// shows 0x1D first, although nothing is loading, and an armed one says nothing. The real one takes up to 2 s
// over it.
func (m *Machine) Connect(ctx context.Context) error {
	began := m.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() { m.attempts = append(m.attempts, Attempt{began, m.clock.Now()}) }()
	if m.connected {
		return errors.New("fakemachine: already connected; the machine takes one connection")
	}
	for m.off || m.app {
		changed := m.changed
		m.mu.Unlock()
		select {
		case <-changed:
			m.mu.Lock()
		case <-ctx.Done():
			m.mu.Lock()
			return fmt.Errorf("fakemachine: %w: %w", link.ErrNotFound, ctx.Err())
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.stream, m.connected = link.NewStream(link.Buffer), true
	m.readyAt = time.Time{}
	if !m.behavior.NoStateReport && m.state != armed {
		if m.state == m.idle() && m.nap == up {
			m.send(machineState, 0xC1, loading, 0, 0, 0)
		}
		m.reportState()
	}
	m.flush()
	return nil
}

// Notifications implements link.Transport.
func (m *Machine) Notifications() <-chan []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stream == nil {
		return link.Closed()
	}
	return m.stream.C()
}

// Disconnect implements link.Transport.
func (m *Machine) Disconnect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop()
	return nil
}

// Write implements link.Transport.
func (m *Machine) Write(ctx context.Context, b []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	problem, err := m.write(b)
	if problem != nil {
		m.report("fakemachine: frame % x: %v", b, problem)
	}
	return err
}

func (m *Machine) write(b []byte) (problem, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.connected {
		return nil, link.ErrNotConnected
	}
	if m.failWrite {
		m.failWrite = false
		return nil, errors.New("fakemachine: write failed")
	}
	m.frames = append(m.frames, Received{m.clock.Now(), bytes.Clone(b)})
	if m.dropAfter > 0 {
		if m.dropAfter--; m.dropAfter == 0 {
			m.drop()
		}
	}
	defer m.flush()
	f, err := protocol.Decode(b)
	if err != nil {
		return err, nil
	}
	return m.handle(f, b), nil
}

// The rest needs mu.

func (m *Machine) wake() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *Machine) drop() {
	if m.connected {
		m.connected = false
		m.incoming, m.unasked = [3][]byte{}, nil
		m.stream.Close()
	}
}

func (m *Machine) idle() byte {
	if m.auto {
		return autoIdle
	}
	return idle
}

func (m *Machine) brewing() bool {
	return bytes.IndexByte([]byte{starting, pouring, pouringB, pouringC}, m.state) >= 0
}

func (m *Machine) send(code uint16, payload ...byte) {
	m.outbox = append(m.outbox, protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: code, Payload: payload}))
}

func (m *Machine) flush() {
	out := m.outbox
	m.outbox = nil
	if !m.connected || m.behavior.Mute || len(out) == 0 {
		return
	}
	if m.behavior.Joined {
		out = [][]byte{bytes.Join(out, nil)}
	}
	for _, b := range out {
		m.stream.Push(b)
	}
}

func (m *Machine) ack(code uint16) { m.send(code, 0xC1) }

func (m *Machine) reportState() {
	switch m.nap {
	case dozing:
		m.send(machineState, 0xC1, resting, 0, 0, 0)
	case sleeping:
		m.send(asleep, 0xC1)
	default:
		m.send(machineState, 0xC1, m.state, 0, 0, 0)
	}
}

func (m *Machine) setNap(n nap) {
	m.nap, m.alone = n, m.clock.Now()
	m.reportState()
}

func (m *Machine) setState(code byte) {
	m.state, m.nap, m.alone = code, up, m.clock.Now()
	m.reportState()
}

func (m *Machine) weigh(waterG, coffeeG float64) {
	float := func(v float64) []byte {
		return binary.LittleEndian.AppendUint32([]byte{0xC1}, math.Float32bits(float32(v)))
	}
	if m.nap == sleeping {
		m.send(cupWeight, float(frozenCup)...)
		return
	}
	m.send(waterWeight, float(waterG*1000)...)
	m.send(cupWeight, float(coffeeG)...)
}

func (m *Machine) begin() {
	m.starts++
	m.brewSince, m.brewDose = m.clock.Now(), m.dose
	m.setState(starting)
}

// information is the answer to the handshake, with no serial number in it.
func information() []byte {
	b := make([]byte, 1+37)
	b[0] = 0xC1
	copy(b[1:], "NOT-A-SERIAL")
	copy(b[1+13:], "FAKE")
	copy(b[1+19:], "V12.0D.500")
	b[1+33] = 1
	return b
}

var (
	one         = []byte{1}
	openSession = []byte{1, 0xB9, 0, 0, 0, 1, 0, 0, 0}
	toPro       = []byte{1, 0, 0, 0, 0}
	toAuto      = []byte{1, 0x91, 0x32, 0x78, 0x56}
)

// handle acts on a frame, and returns what is wrong with it if the documented
// protocol has no such frame.
func (m *Machine) handle(f protocol.Frame, raw []byte) error {
	want := protocol.TypeCommand
	if f.Cmd == preset || f.Cmd == mode {
		want = protocol.TypeDial
	}
	if f.Type != want {
		return fmt.Errorf("command %#04x with type %d", f.Cmd, f.Type)
	}
	p := f.Payload
	badPayload := fmt.Errorf("command %#04x with payload % x", f.Cmd, p)

	switch {
	case f.Cmd == sessionStart:
	case m.nap == sleeping, m.nap == dozing && f.Cmd != statusQuery && f.Cmd != cancelBrew:
		return nil
	}

	switch f.Cmd {
	case sessionStart:
		if !bytes.Equal(p, openSession) {
			return badPayload
		}
		m.ack(f.Cmd)
		if m.nap != up && m.behavior.StaysAsleep {
			break
		}
		m.alone = m.clock.Now()
		if m.nap == sleeping {
			m.nap = dozing
			m.send(awake, 0xC1)
		}
		if m.behavior.SessionLoading {
			now := m.clock.Now()
			m.unasked = []report{
				{now.Add(cmp.Or(m.behavior.LoadingAfter, loadingAfter)), true},
				{now.Add(cmp.Or(m.behavior.RestAfter, restAfter)), false},
			}
		}

	case statusQuery:
		if !bytes.Equal(p, one) {
			return badPayload
		}
		if m.nap != up && m.behavior.StaysAsleep {
			m.ack(f.Cmd)
			break
		}
		m.nap, m.alone = up, m.clock.Now()
		if m.readyAt.IsZero() {
			m.readyAt = m.clock.Now().Add(settle)
		}
		if m.behavior.ShortAck {
			m.ack(f.Cmd)
		} else {
			m.send(f.Cmd, 0xC1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x10, 0, m.state)
		}
		m.send(machineInfo, information()...)
		if !m.behavior.NoStateReport && m.state != armed {
			m.reportState()
		}
		m.send(awake, 0xC1)

	case dose:
		if len(p) != 13 || p[0] != 1 || !bytes.Equal(p[1:9], make([]byte, 8)) { // bypass water has not been tried
			return badPayload
		}
		m.dose = int(binary.LittleEndian.Uint32(p[9:]))
		m.ack(f.Cmd)

	case cup:
		if len(p) != 9 || p[0] != 1 {
			return badPayload
		}
		m.ack(f.Cmd)

	case recipeGrind, recipeNoGrind:
		if len(p) == 0 || p[0] != 1 {
			return badPayload
		}
		r, err := readRecipe(p[1:])
		if err != nil {
			return err
		}
		if (f.Cmd == recipeNoGrind) != (r.grind == noGrind) {
			return fmt.Errorf("command %#04x with grind byte %#02x", f.Cmd, r.grind)
		}
		// What a real one does with these is not known, so nothing may send them.
		if r.bypass || r.pours == 1 {
			return fmt.Errorf("a load with bypass water or a single pour, which has not been tried: % x", p)
		}
		m.load(f.Cmd, r)

	case commit:
		if !bytes.Equal(p, one) {
			return badPayload
		}
		m.commit()

	case startBrew:
		if !bytes.Equal(p, one) {
			return badPayload
		}
		switch {
		case m.behavior.SwallowStart:
		case m.state == confirm:
			m.begin()
		case m.brewing():
			m.setState(armed)
		}

	case cancelBrew:
		if !bytes.Equal(p, one) {
			return badPayload
		}
		m.ack(f.Cmd)
		if m.state == armed || m.state == confirm || m.brewing() {
			m.setState(m.idle())
		}

	case mode:
		if !bytes.Equal(p, toPro) && !bytes.Equal(p, toAuto) {
			return badPayload
		}
		m.auto = bytes.Equal(p, toAuto)
		m.ack(f.Cmd)
		if m.state == confirm || m.brewing() {
			break
		}
		if m.state != saving {
			m.state = m.idle()
		}
		m.reportState()

	case preset:
		// Scale on for an Omni dripper or another cup, or off for an Omni one.
		if len(p) < 3 || p[0] != 1 || p[1] > 2 || p[2] != 0x12 && p[2] != 0x15 && p[2] != 0x02 {
			return badPayload
		}
		if _, err := readRecipe(p[3:]); err != nil {
			return err
		}
		m.preset(int(p[1]), raw)

	default:
		return fmt.Errorf("unknown command %#04x", f.Cmd)
	}
	return nil
}

func (m *Machine) load(code uint16, r recipeBytes) {
	m.ack(code)
	now := m.clock.Now()
	switch {
	case m.readyAt.IsZero() || now.Before(m.readyAt): // rushed
	case m.state == confirm || m.state == saving || m.brewing():
	// The ratio byte is ten times water over dose. Which way the machine
	// rounds an exact half is not known, so either will do.
	case m.dose == 0 || 2*max(r.ratio*m.dose-10*r.ml, 10*r.ml-r.ratio*m.dose) > m.dose:
		m.setState(loading)
		m.send(invalidRecipe, 0xC1)
		m.setState(m.idle())
	default:
		m.waterML = r.ml
		m.setState(loading)
		m.setState(armed)
	}
}

func (m *Machine) commit() {
	if m.behavior.SwallowCommit {
		return
	}
	m.ack(commit)
	switch {
	case m.state != armed:
	case m.behavior.NoWater:
		m.setState(noWater)
	case m.behavior.NoBeans:
		m.setState(noBeans)
	default:
		m.brewSince = m.clock.Now()
		m.setState(confirm)
		if !m.behavior.CommitWaits && m.behavior.CommitPause == 0 {
			m.begin()
		}
	}
}

func (m *Machine) preset(slot int, raw []byte) {
	if m.auto {
		m.setState(autoIdle)
		return
	}
	m.send(preset, 0xC2)
	if m.state == confirm || m.brewing() {
		return
	}
	if slot == 0 {
		m.incoming = [3][]byte{}
	}
	m.incoming[slot] = bytes.Clone(raw)
	if m.state != saving {
		m.setState(saving)
	}
	for _, p := range m.incoming {
		if p == nil {
			return
		}
	}
	m.presets, m.incoming = m.incoming, [3][]byte{}
	m.send(presetsStored, 0xC1)
	m.setState(saved)
	m.setState(m.idle())
}

type recipeBytes struct {
	ml, grind, ratio int
	pours            int
	bypass           bool
}

// readRecipe reads a recipe payload without its leading 01.
func readRecipe(b []byte) (recipeBytes, error) {
	bad := fmt.Errorf("recipe payload % x", b)
	if len(b) < 3 || len(b) != 1+int(b[0])+2 {
		return recipeBytes{}, bad
	}
	r := recipeBytes{grind: int(b[len(b)-2]), ratio: int(b[len(b)-1])}
	if r.grind != noGrind && (r.grind < 1 || r.grind > maxGrind) {
		return r, fmt.Errorf("grind byte %#02x", r.grind)
	}
	pours := b[1 : len(b)-2]
	if len(pours) == 0 {
		return r, bad
	}
	for len(pours) > 0 {
		// A pour over 127 ml begins with 4-byte segments of 127 ml. In a whole
		// pour byte 5 is always 0; after a 4-byte segment it is a temperature.
		size := pourBytes
		if pours[0] == fullPour && len(pours) > 5 && pours[5] != 0 {
			size = 4
		}
		if len(pours) < size {
			return r, bad
		}
		if size == pourBytes && pours[7] == 0 {
			// No flow: bypass water, which the ratio does not count. It has been
			// seen only at the end, after a pour, with nothing else set.
			if r.pours == 0 || len(pours) != size || !bytes.Equal(pours[2:], make([]byte, 6)) {
				return r, bad
			}
			r.bypass = true
			return r, nil
		}
		if size == pourBytes {
			r.pours++
		}
		r.ml += int(pours[0])
		pours = pours[size:]
	}
	return r, nil
}
