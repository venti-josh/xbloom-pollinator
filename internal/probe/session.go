package probe

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// sendable is every documented command this tool can write, all of the command
// type. Commit (0x1F42) and start (0x9E46) are not in it, and try-read's one
// frame is confined to codes far from them, so no subcommand can brew.
var sendable = map[uint16]bool{
	0x1FA4: true, // session start
	0x1F56: true, // status handshake
	0x1FA6: true, // dose
	0x1FA8: true,
	0x1F41: true, // recipe
	0x9E47: true, // cancel
}

// pace holds the waits of the subcommands.
type pace struct {
	sessionStart, handshake, dose, cup time.Duration // after each load step
	arm                                time.Duration // for the armed state
	baseline                           time.Duration // before try-read sends
	afterStop                          time.Duration // try-read's watch after Ctrl-C
	afterCancel                        time.Duration
	beforeWake                         time.Duration // from resting or sleep to the handshake
	weights                            time.Duration // between weight summaries
	connect                            time.Duration // for one attempt
	retry, retryMax                    time.Duration // hold's backoff
}

// The load waits are those of docs/protocol.md, "Loading a recipe".
var defaultPace = pace{
	sessionStart: 500 * time.Millisecond,
	handshake:    2 * time.Second,
	dose:         400 * time.Millisecond,
	cup:          400 * time.Millisecond,
	arm:          10 * time.Second,
	baseline:     3 * time.Second,
	afterCancel:  5 * time.Second,
	afterStop:    3 * time.Second,
	beforeWake:   20 * time.Second,
	weights:      10 * time.Second,
	connect:      45 * time.Second,
	retry:        time.Second,
	retryMax:     10 * time.Second,
}

type weights struct {
	n              int
	min, max, last float64
}

// session is one subcommand's use of the link: it prints everything sent and
// received, through the redactor.
type session struct {
	t         link.Transport
	out       io.Writer
	red       *redactor
	pace      pace
	summarize bool // summarise weight readings instead of printing each

	weights       map[string]*weights
	notifications int
	acked         map[uint16]bool
	state         byte
	sawState      bool
	sawInfo       bool
	lost          uint64

	try     *attempted    // what try-read may send
	observe func(rxFrame) // sees each frame received
}

func newSession(t link.Transport, out io.Writer, p pace) *session {
	return &session{t: t, out: out, red: &redactor{}, pace: p, weights: map[string]*weights{}, acked: map[uint16]bool{}}
}

func (s *session) line(kind, text string) {
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	io.WriteString(s.out, s.red.text(stamp+" "+kind+" "+text)+"\n")
}

func (s *session) logf(format string, a ...any) { s.line("--", fmt.Sprintf(format, a...)) }

func (s *session) connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.pace.connect)
	defer cancel()
	if err := s.t.Connect(ctx); err != nil {
		return err
	}
	if a, ok := s.t.(interface{ PrivateAddress() string }); ok {
		s.red.address(a.PrivateAddress())
	}
	s.logf("connected and subscribed")
	if w, ok := s.t.(interface{ WriteLimit() int }); ok && w.WriteLimit() > 0 {
		s.logf("longest write this connection takes: %d bytes", w.WriteLimit())
	}
	return nil
}

func (s *session) disconnect() {
	if err := s.t.Disconnect(); err != nil {
		s.logf("disconnect: %v", err)
	}
}

// send writes one frame, if it is a command this tool may send.
func (s *session) send(ctx context.Context, b []byte) error {
	f, err := protocol.Decode(b)
	if err != nil {
		return fmt.Errorf("probe: will not send %x: %w", b, err)
	}
	first := s.try.allows(f)
	if !first && !(f.Type == protocol.TypeCommand && sendable[f.Cmd]) {
		return fmt.Errorf("probe: will not send command 0x%04X", f.Cmd)
	}
	name := commandNames[f.Cmd]
	if first {
		// Once, even if the write fails: it may still have gone.
		s.try.sent = true
		name = fmt.Sprintf("try-read code %d", f.Cmd)
	}
	if err := s.t.Write(ctx, b); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	s.line("tx", hex.EncodeToString(b)+"  "+name)
	return nil
}

// receive prints one packet and reports whether until matched any frame in it.
func (s *session) receive(packet []byte, until func(protocol.Frame) bool) (hit bool) {
	for _, rx := range s.red.packet(packet) {
		s.notifications++
		s.sawInfo = s.sawInfo || rx.info
		if s.observe != nil {
			s.observe(rx)
		}
		if rx.ok {
			s.acked[rx.frame.Cmd] = true
			if state, ok := stateOf(rx.frame); ok {
				s.state, s.sawState = state, true
			}
			if until != nil && until(rx.frame) {
				hit = true
			}
			if name, grams, ok := weightOf(rx.frame); ok && s.summarize {
				s.weigh(name, grams)
				continue
			}
		}
		s.line("rx", rx.hex+"  "+rx.desc)
	}
	return hit
}

func (s *session) weigh(name string, grams float64) {
	w := s.weights[name]
	if w == nil {
		w = &weights{min: math.Inf(1), max: math.Inf(-1)}
		s.weights[name] = w
	}
	w.n++
	w.last = grams
	if !math.IsNaN(grams) {
		w.min, w.max = min(w.min, grams), max(w.max, grams)
	}
}

// flush prints what has built up since the last flush.
func (s *session) flush() {
	for _, name := range []string{"water weight", "cup weight"} {
		if w := s.weights[name]; w != nil {
			s.logf("%s: %d readings, %.1f to %.1f g, last %.1f g", name, w.n, w.min, w.max, w.last)
			delete(s.weights, name)
		}
	}
	if n := s.dropped(); n > s.lost {
		s.logf("WARNING: %d notification packets lost to a full buffer", n-s.lost)
		s.lost = n
	}
}

func (s *session) dropped() uint64 {
	if d, ok := s.t.(interface{ Dropped() uint64 }); ok {
		return d.Dropped()
	}
	return 0
}

type ending int

const (
	waited  ending = iota // the time passed, or ctx ended
	closed                // the connection ended
	matched               // until returned true
)

// listen prints notifications for d, or without limit if d is negative.
func (s *session) listen(ctx context.Context, d time.Duration, until func(protocol.Frame) bool) ending {
	var timeout <-chan time.Time
	if d >= 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		timeout = timer.C
	}
	summary := time.NewTicker(s.pace.weights)
	defer summary.Stop()
	ch := s.t.Notifications()
	for {
		select {
		case packet, ok := <-ch:
			if !ok {
				return closed
			}
			if s.receive(packet, until) {
				return matched
			}
		case <-summary.C:
			s.flush()
		case <-timeout:
			return waited
		case <-ctx.Done():
			return waited
		}
	}
}

// drain prints the notifications already waiting.
func (s *session) drain() { s.take(link.Buffer) }

// take prints up to n waiting notifications.
func (s *session) take(n int) {
	ch := s.t.Notifications()
	for range n {
		select {
		case packet, ok := <-ch:
			if !ok {
				return
			}
			s.receive(packet, nil)
		default:
			return
		}
	}
}

// handshake opens a session and asks the machine to report itself.
func (s *session) handshake(ctx context.Context) (ending, error) {
	if err := s.send(ctx, protocol.SessionStart()); err != nil {
		return waited, err
	}
	if s.listen(ctx, s.pace.sessionStart, nil) == closed {
		return closed, nil
	}
	return waited, s.send(ctx, protocol.StatusQuery())
}
