package probe

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

var errLinkLost = errors.New("link lost")

// open connects and runs the handshake.
func (s *session) open(ctx context.Context) error {
	if err := s.connect(ctx); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	end, err := s.handshake(ctx)
	if err == nil && end == closed {
		err = errLinkLost
	}
	return err
}

func (s *session) status(ctx context.Context, d time.Duration) int {
	defer s.disconnect()
	if err := s.open(ctx); err != nil {
		s.logf("%v", err)
		return 1
	}
	end := s.listen(ctx, d, nil)
	s.flush()
	s.logf("notifications: %d", s.notifications)
	s.logf("machine state decoded: %s; machine information decoded: %s", yesNo(s.sawState), yesNo(s.sawInfo))
	switch {
	case end == closed:
		s.logf("%v", errLinkLost)
	case !s.sawState && !s.sawInfo:
		s.logf("the machine did not report itself")
	default:
		return 0
	}
	return 1
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// The example recipe of docs/protocol.md: 15 g, grind 60, four spiral pours.
var (
	exampleDose   = []byte{0x01, 0, 0, 0, 0, 0, 0, 0, 0, 15, 0, 0, 0}
	exampleValues = []byte{0x01, 0, 0, 0xDC, 0x42, 0, 0, 0xB4, 0x42} // 110.0, 90.0
	exampleRecipe = []byte{
		0x01, 0x20,
		50, 92, 2, 2, 0xD3, 0, 120, 30,
		70, 91, 2, 0, 0xFB, 0, 0, 30,
		65, 90, 2, 0, 0xFB, 0, 0, 30,
		55, 90, 2, 0, 0xFB, 0, 0, 30,
		60, 160,
	}
)

func command(cmd uint16, payload []byte) []byte {
	return protocol.Encode(protocol.Frame{Type: protocol.TypeCommand, Cmd: cmd, Payload: payload})
}

// loadExample arms the machine with the example recipe. It never starts a brew.
func (s *session) loadExample(ctx context.Context) int {
	defer s.disconnect()
	steps := []struct {
		frame []byte
		pause time.Duration
	}{
		{protocol.SessionStart(), s.pace.sessionStart},
		{protocol.StatusQuery(), s.pace.handshake},
		{command(0x1FA6, exampleDose), s.pace.dose},
		{command(0x1FA8, exampleValues), s.pace.cup},
		{command(0x1F41, exampleRecipe), 0},
	}
	notArmed := func(why string) int {
		s.flush()
		s.logf("ARMED STATE NOT SEEN: %s", why)
		s.logf("to be sure the machine is left disarmed, run `probe cancel`")
		return 1
	}
	if err := s.connect(ctx); err != nil {
		return notArmed("connect: " + err.Error())
	}
	for i, step := range steps {
		if i == len(steps)-1 {
			// Only a state sent after the recipe says anything about it.
			s.drain()
			s.sawState = false
		}
		if err := s.send(ctx, step.frame); err != nil {
			return notArmed(err.Error())
		}
		if step.pause > 0 && s.listen(ctx, step.pause, nil) == closed {
			return notArmed(errLinkLost.Error())
		}
		if ctx.Err() != nil {
			return notArmed("interrupted")
		}
	}
	var answer byte // the state that settled it
	end := s.listen(ctx, s.pace.arm, func(f protocol.Frame) bool {
		state, ok := stateOf(f)
		if !ok || answer != 0 || state != 0x1F && state != 0x0C && state != 0x0F {
			return false
		}
		answer = state
		return true
	})
	var acked []string
	for _, cmd := range []uint16{0x1FA4, 0x1F56, 0x1FA6, 0x1FA8, 0x1F41} {
		if s.acked[cmd] {
			acked = append(acked, fmt.Sprintf("0x%04X", cmd))
		}
	}
	s.logf("acknowledged: %s", orNone(acked))
	switch {
	case answer == 0x1F:
		s.flush()
		s.logf("ARMED: the machine reported state 0x1F. Nothing was started.")
		s.logf("do not approve it on the machine unless you want to brew; `probe cancel` disarms it")
		return 0
	case end == matched:
		return notArmed(stateText(answer))
	case end == closed:
		return notArmed(errLinkLost.Error())
	case ctx.Err() != nil:
		return notArmed("interrupted")
	}
	last := "none"
	if s.sawState {
		last = stateText(s.state)
	}
	return notArmed(fmt.Sprintf("no armed state within %s (last state after the recipe: %s)", s.pace.arm, last))
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// Only these states, seen after a cancel, show that no recipe is loaded:
// idle, coffee ready, presets saved, and brew complete (or Auto mode).
var clearStates = []byte{0x01, 0x24, 0x25, 0x41}

func (s *session) cancel(ctx context.Context) int {
	defer s.disconnect()
	err := s.open(ctx)
	if err == nil {
		// The handshake wait lets a fresh connection settle.
		if s.listen(ctx, s.pace.handshake, nil) == closed {
			err = errLinkLost
		} else {
			// Nothing seen before the cancel says what the cancel did.
			s.drain()
			s.sawState, s.notifications, s.acked = false, 0, map[uint16]bool{}
			err = s.send(ctx, command(0x9E47, []byte{0x01}))
		}
	}
	if err != nil {
		s.logf("cancel not sent: %v", err)
		s.logf("the machine may still be armed; check it")
		return 1
	}
	end := s.listen(ctx, s.pace.afterCancel, nil)
	s.flush()
	var why string
	switch {
	case s.sawState && slices.Contains(clearStates, s.state):
		s.logf("cancel was sent; the machine then reported %s", stateText(s.state))
		return 0
	case s.sawState:
		why = "the machine then reported " + stateText(s.state)
	case end == closed:
		why = "the link was lost before the machine reported a state"
	case s.notifications == 0:
		why = "the machine sent nothing back"
	default:
		why = "the machine reported no state"
	}
	s.logf("cancel was sent, but %s: the machine may still be armed; check it", why)
	return 1
}

// The signs of a machine left alone (docs/protocol.md, "Machine states").
const (
	stateResting = 0x0A
	cmdAsleep    = 0x1F49
)

// wakeUp listens until the connection ends. The first time the machine rests,
// and every time it falls asleep, it repeats the handshake a while later, to see
// whether that wakes it. It sends nothing if the machine reports a state in
// between: someone may be using it.
func (s *session) wakeUp(ctx context.Context) (ending, error) {
	rested := false
	for {
		var sign string
		end := s.listen(ctx, -1, func(f protocol.Frame) bool {
			state, ok := stateOf(f)
			switch {
			case ok && state == stateResting && !rested:
				rested, sign = true, "rests"
			case f.Type == protocol.TypeNotify && f.Cmd == cmdAsleep:
				sign = "sleeps"
			default:
				return false
			}
			return true
		})
		if end != matched {
			return end, nil
		}
		s.logf("the machine %s: handshake in %s", sign, s.pace.beforeWake)
		switch s.listen(ctx, s.pace.beforeWake, func(f protocol.Frame) bool { _, ok := stateOf(f); return ok }) {
		case closed:
			return closed, nil
		case matched:
			s.logf("the machine reported a state by itself: nothing sent")
			continue
		}
		if ctx.Err() != nil {
			return waited, nil
		}
		if end, err := s.handshake(ctx); err != nil || end == closed {
			return end, err
		}
	}
}

// hold stays connected for d, reconnecting after each drop.
// With wake it also tries to wake the machine: see wakeUp.
func (s *session) hold(ctx context.Context, d time.Duration, wake bool) int {
	ctx, stop := context.WithTimeout(ctx, d)
	defer stop()
	defer s.disconnect()

	start := time.Now()
	var (
		reconnects []time.Duration
		drops      int
		connected  bool
		ever       bool
		lostAt     time.Time
		backoff    = s.pace.retry
	)
	wait := func() {
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
		backoff = min(2*backoff, s.pace.retryMax)
	}
	for ctx.Err() == nil {
		if err := s.connect(ctx); err != nil {
			if ctx.Err() == nil {
				s.logf("connect failed: %v", err)
				if errors.Is(err, link.ErrBusy) {
					s.logf("the Bluetooth stack has not finished an earlier attempt; if this repeats, stop probe and start it again")
				}
				wait()
			}
			continue
		}
		connected, ever = true, true
		if !lostAt.IsZero() {
			took := time.Since(lostAt).Round(time.Millisecond)
			reconnects = append(reconnects, took)
			lostAt = time.Time{}
			s.logf("reconnected after %s", took)
		}
		end, err := s.handshake(ctx)
		if err == nil && end != closed {
			backoff = s.pace.retry
			if wake {
				end, err = s.wakeUp(ctx)
			} else {
				end = s.listen(ctx, -1, nil)
			}
		}
		s.flush()
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			s.logf("%v", err)
		}
		drops++
		connected, lostAt = false, time.Now()
		s.logf("link lost")
		s.disconnect()
		if err != nil {
			wait()
		}
	}

	s.flush()
	s.logf("summary: ran %s; notifications: %d; drops: %d", time.Since(start).Round(time.Millisecond), s.notifications, drops)
	if len(reconnects) > 0 {
		var took []string
		for _, r := range reconnects {
			took = append(took, r.String())
		}
		s.logf("reconnect times: %s (longest %s)", strings.Join(took, ", "), slices.Max(reconnects))
	}
	s.logf("notification packets lost to a full buffer: %d", s.dropped())
	switch {
	case !ever:
		s.logf("never connected")
	case !connected:
		s.logf("the link was not reconnected by the end")
	default:
		return 0
	}
	return 1
}
