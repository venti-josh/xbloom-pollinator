package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// try-read looks for a way to read what is stored on the dial, which nothing
// documents (docs/protocol.md, "Reading the dial"). It sends one code whose
// effect is unknown, so it is fenced: a short range of codes beside the preset
// commands, only with the machine empty and idle, once, and watched.
const (
	firstReadCode = 11500
	lastReadCode  = 11520
	maxPayload    = 16
)

// readable reports whether try-read may send code. 0x2CF6 writes a preset and
// 0x2CF7 switches mode, so they are out although they are in the range.
func readable(code int64) bool {
	return code >= firstReadCode && code <= lastReadCode && code != 0x2CF6 && code != 0x2CF7
}

// checkPayload also keeps a whole other frame from riding inside the one sent,
// in case the machine looks for frame starts rather than counting lengths.
func checkPayload(p []byte) error {
	if len(p) > maxPayload {
		return fmt.Errorf("a payload is at most %d bytes", maxPayload)
	}
	if bytes.IndexByte(p, 0x58) >= 0 {
		return errors.New("a payload may not contain 0x58, the byte that starts a frame")
	}
	return nil
}

// attempted is the one undocumented frame a session may send.
type attempted struct {
	typ     byte
	cmd     uint16
	payload []byte
	sent    bool
}

func (a *attempted) allows(f protocol.Frame) bool {
	return a != nil && !a.sent && f.Type == a.typ && f.Cmd == a.cmd &&
		(f.Type == protocol.TypeCommand || f.Type == protocol.TypeDial) &&
		readable(int64(f.Cmd)) && checkPayload(f.Payload) == nil
}

var (
	// The code is sent only when the machine is idle or at the Auto selector.
	restingStates = []byte{0x01, 0x41}
	// The only states that need no cancel afterwards: idle, the Auto
	// selector, and the two of saving presets. Anything else may be a brew in
	// waiting; with the machine empty, even a refusal for no water or beans.
	harmlessAfter = []byte{0x01, 0x41, 0x25, 0x43}
)

// replies is what arrived after the code was sent.
type replies struct {
	before     map[uint16]bool // codes seen beforehand
	acked      bool
	newCodes   []uint16 // in order of appearance
	lengths    map[uint16][]int
	states     []byte // the state before, then each change
	stirred    string // the first state that calls for cancel
	unreadable int
}

func (r *replies) observe(rx rxFrame, cmd uint16) {
	if !rx.ok {
		r.unreadable++
		return
	}
	f := rx.frame
	r.acked = r.acked || f.Cmd == cmd
	if state, ok := stateOf(f); ok {
		if len(r.states) == 0 || r.states[len(r.states)-1] != state {
			r.states = append(r.states, state)
		}
		if r.stirred == "" && !slices.Contains(harmlessAfter, state) {
			r.stirred = stateText(state)
		}
	} else if r.stirred == "" && f.Type == protocol.TypeNotify && f.Cmd == cmdState {
		r.stirred = "a state this tool cannot read"
	}
	if _, _, weight := weightOf(f); weight || r.before[f.Cmd] {
		return
	}
	n := len(f.Payload)
	if n > 0 && (f.Payload[0] == 0xC1 || f.Payload[0] == 0xC2) {
		n-- // the marker is not data
	}
	if _, seen := r.lengths[f.Cmd]; !seen {
		r.newCodes = append(r.newCodes, f.Cmd)
	}
	if !slices.Contains(r.lengths[f.Cmd], n) {
		r.lengths[f.Cmd] = append(r.lengths[f.Cmd], n)
	}
}

func (s *session) summarise(r *replies) {
	s.logf("summary: code %d (0x%04X) acknowledged: %s", s.try.cmd, s.try.cmd, yesNo(r.acked))
	var codes []string
	for _, cmd := range r.newCodes {
		var lengths []string
		for _, n := range r.lengths[cmd] {
			lengths = append(lengths, fmt.Sprint(n))
		}
		codes = append(codes, fmt.Sprintf("0x%04X (data length %s)", cmd, strings.Join(lengths, ", ")))
	}
	s.logf("summary: notification codes not in the baseline: %s", orNone(codes))
	if len(r.states) > 1 {
		var after []string
		for _, state := range r.states[1:] {
			after = append(after, fmt.Sprintf("0x%02X", state))
		}
		s.logf("summary: state changed: yes: 0x%02X, then %s", r.states[0], strings.Join(after, ", "))
	} else {
		s.logf("summary: state changed: no (%s)", stateText(r.states[0]))
	}
	if r.unreadable > 0 {
		s.logf("summary: unreadable notifications: %d", r.unreadable)
	}
	if s.red.hideUnknown {
		s.logf("summary: reply data is hidden because the serial number was not read; --show-private shows it, in output not to be published")
	}
	s.logf("summary: what these replies mean is not known")
}

// tryRead sends the session's one undocumented frame and watches for d.
func (s *session) tryRead(ctx context.Context, d time.Duration) int {
	defer s.disconnect()
	notSent := func(why string) int {
		s.flush()
		s.logf("code %d not sent: %s", s.try.cmd, why)
		return 1
	}
	if err := s.open(ctx); err != nil {
		return notSent(err.Error())
	}
	// Let the connection settle, then see what the machine says unprompted.
	for _, wait := range []time.Duration{s.pace.handshake, s.pace.baseline} {
		if s.listen(ctx, wait, nil) == closed {
			return notSent(errLinkLost.Error())
		}
	}
	s.drain()
	if ctx.Err() != nil {
		return notSent("interrupted")
	}
	if !s.sawState {
		return notSent("the machine has reported no state, so it is not known to be idle")
	}
	s.logf("machine state before sending: %s", stateText(s.state))
	if !slices.Contains(restingStates, s.state) {
		return notSent("the machine is not idle")
	}

	r := &replies{before: map[uint16]bool{}, lengths: map[uint16][]int{}, states: []byte{s.state}}
	for cmd := range s.acked {
		r.before[cmd] = true
	}
	// Without the serial number, it could not be recognised in a reply.
	s.red.hideUnknown = !s.red.off && !s.sawInfo
	s.observe = func(rx rxFrame) { r.observe(rx, s.try.cmd) }
	if !s.red.off && !s.red.addressKnown {
		s.logf("WARNING: this computer does not give the machine's Bluetooth address, so it is not masked below; check replies for it before publishing them")
	}
	code := 0
	frame := protocol.Encode(protocol.Frame{Type: s.try.typ, Cmd: s.try.cmd, Payload: s.try.payload})
	if err := s.send(ctx, frame); err != nil {
		if !s.try.sent {
			return notSent(err.Error())
		}
		code = 1
		s.logf("%v: it may have been sent; check the machine", err)
	}
	stirred := func(protocol.Frame) bool { return r.stirred != "" }
	end := s.listen(ctx, d, stirred)
	interrupted := ctx.Err() != nil
	// After Ctrl-C the cancel must still go out, and a state may be on its way.
	uncancelled := context.WithoutCancel(ctx)
	if interrupted && end == waited && r.stirred == "" {
		s.logf("%s", stillWatching(s.pace.afterStop))
		end = s.listen(uncancelled, s.pace.afterStop, stirred)
	}
	if end == waited {
		s.drain()
	}

	switch {
	case r.stirred != "":
		code = 1
		s.cancelAfterCode(uncancelled, r)
	case end == closed:
		code = 1
		s.logf("the link was lost after the code was sent: check the machine")
	case interrupted:
		code = 1
		s.logf("interrupted: the machine is no longer watched, so check it")
	}
	s.flush()
	s.summarise(r)
	return code
}

// stillWatching is said on the first Ctrl-C. A second one kills the program.
func stillWatching(d time.Duration) string {
	return fmt.Sprintf("interrupted: still watching for %s (Ctrl-C again ends at once, without disconnecting)", d)
}

// cancelAfterCode sends cancel, then says whether the machine is clear of it.
func (s *session) cancelAfterCode(ctx context.Context, r *replies) {
	// What is waiting now arrived before the cancel.
	queued := len(s.t.Notifications())
	err := s.send(ctx, command(0x9E47, []byte{0x01}))
	s.logf("!!! AFTER THE CODE THE MACHINE REPORTED %s", r.stirred)
	if err != nil {
		s.logf("!!! CANCEL COULD NOT BE SENT (%v): the machine may still be armed; go to it and stop it", err)
		return
	}
	s.logf("!!! SENT CANCEL: check the machine")
	s.take(queued)
	s.sawState = false
	s.listen(ctx, s.pace.afterCancel, nil)
	s.drain()
	if s.sawState && slices.Contains(clearStates, s.state) {
		s.logf("after cancel the machine reported %s", stateText(s.state))
		return
	}
	s.logf("!!! no clear state followed the cancel: the machine may still be armed")
}
