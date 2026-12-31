package fakemachine_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

var _ link.Transport = (*fakemachine.Machine)(nil)

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func example() recipe.Recipe {
	return recipe.Recipe{
		Name: "Example", DoseG: 15, Grind: 60, RPM: 120,
		Pours: []recipe.Pour{
			{VolumeML: 200, TempC: 92, Pattern: recipe.Spiral, Agitate: true, PauseS: 45, FlowRate: 3},
			{VolumeML: 40, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3},
		},
	}
}

// rig talks to a fake machine directly, without an owner.
type rig struct {
	t     *testing.T
	clock *fakemachine.Clock
	m     *fakemachine.Machine
}

func newRig(t *testing.T) *rig {
	clock := fakemachine.NewClock(start, nil)
	return &rig{t, clock, fakemachine.New(clock, t.Errorf)}
}

func (r *rig) connect() {
	r.t.Helper()
	if err := r.m.Connect(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	r.events() // what it says unasked
}

func (r *rig) write(frames ...[]byte) {
	r.t.Helper()
	for _, f := range frames {
		if err := r.m.Write(context.Background(), f); err != nil {
			r.t.Fatal(err)
		}
	}
}

// load writes the load sequence with its waits.
func (r *rig) load() {
	r.t.Helper()
	steps, err := protocol.LoadSteps(example())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range steps {
		r.write(s.Frame)
		r.clock.Advance(s.Wait)
	}
}

func (r *rig) events() []protocol.Event {
	r.t.Helper()
	var got []protocol.Event
	for {
		select {
		case p, ok := <-r.m.Notifications():
			if !ok {
				return got
			}
			for _, f := range protocol.Split(p) {
				e, ok := protocol.ParseNotification(f)
				if !ok {
					r.t.Fatalf("the fake sent % x, which is not a notification", f)
				}
				got = append(got, e)
			}
		default:
			return got
		}
	}
}

// states are the state codes received since the last call.
func (r *rig) states() string {
	r.t.Helper()
	var codes []string
	for _, e := range r.events() {
		if e.Kind == protocol.KindState && e.Raw != 0 {
			codes = append(codes, fmt.Sprintf("%02x", e.Raw))
		}
	}
	return strings.Join(codes, " ")
}

func (r *rig) wantStates(want string) {
	r.t.Helper()
	if got := r.states(); got != want {
		r.t.Errorf("states = %q, want %q", got, want)
	}
}

func TestHandshake(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.write(protocol.SessionStart(), protocol.StatusQuery())
	var kinds []protocol.Kind
	for _, e := range r.events() {
		kinds = append(kinds, e.Kind)
		if e.Kind == protocol.KindMachineInfo && e.Firmware != "V12.0D.500" {
			t.Errorf("firmware = %q", e.Firmware)
		}
	}
	want := []protocol.Kind{protocol.KindAck, protocol.KindAck, protocol.KindMachineInfo, protocol.KindState, protocol.KindState}
	if !slices.Equal(kinds, want) {
		t.Errorf("kinds = %v, want %v", kinds, want)
	}
}

func TestBrewStartedByCommitAlone(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.load()
	r.wantStates("01 1d 1f")
	if r.m.Starts() != 0 {
		t.Fatal("loading started a brew")
	}
	r.write(protocol.Commit())
	r.wantStates("1e 22")
	if r.m.Starts() != 1 {
		t.Errorf("starts = %d, want 1", r.m.Starts())
	}
	// Start sent into the running brew aborts it.
	r.write(protocol.Start())
	r.wantStates("1f")
	if r.m.Starts() != 1 {
		t.Errorf("starts = %d, want 1", r.m.Starts())
	}
}

func TestBrewThatWaitsForStart(t *testing.T) {
	r := newRig(t)
	r.m.Set(func(b *fakemachine.Behavior) { b.CommitWaits = true })
	r.connect()
	r.load()
	r.write(protocol.Commit())
	r.wantStates("01 1d 1f 1e")
	if r.m.Starts() != 0 {
		t.Fatal("started without a start")
	}
	r.write(protocol.Start())
	r.wantStates("22")
	r.m.SetState(0x10)
	r.m.SetState(0x24)
	r.m.SetState(0x01)
	r.wantStates("10 24 01")
	if r.m.Starts() != 1 {
		t.Errorf("starts = %d, want 1", r.m.Starts())
	}
}

func TestCancel(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.load()
	r.write(protocol.Commit())
	r.states()
	r.write(protocol.Cancel())
	r.wantStates("01")
}

// Measured on a real machine.
func TestLoadInAutoModeAndCancelFromArmed(t *testing.T) {
	for _, auto := range []bool{false, true} {
		r, rest := newRig(t), "01"
		if auto {
			r.m.StartInAuto()
			rest = "41"
		}
		r.connect()
		r.load()
		r.wantStates(rest + " 1d 1f")
		r.write(protocol.Cancel())
		got := r.events()
		if len(got) != 2 || got[0].Kind != protocol.KindAck || got[0].Cmd != 0x9E47 || got[1].Kind != protocol.KindState || fmt.Sprintf("%02x", got[1].Raw) != rest {
			t.Errorf("after cancel: %+v, want an acknowledgement and state %s", got, rest)
		}
		if r.m.Auto() != auto {
			t.Error("the mode changed")
		}
		r.write(protocol.Commit())
		r.wantStates("")
	}
}

func TestReportsItsStateUnasked(t *testing.T) {
	r := newRig(t)
	r.m.StartInAuto()
	if err := r.m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.wantStates("1d 41")
	r.m.SetState(0x10)
	r.m.DropLink()
	if err := r.m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.wantStates("10")
}

func TestHandshakeAcknowledgementCarriesData(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.write(protocol.StatusQuery())
	f, err := protocol.Decode(<-r.m.Notifications())
	if err != nil || f.Cmd != 0x1F56 || len(f.Payload) != 1+16 {
		t.Errorf("frame = %+v, %v", f, err)
	}
	r.m.Set(func(b *fakemachine.Behavior) { b.ShortAck = true })
	r.events()
	r.write(protocol.StatusQuery())
	if e := r.events()[0]; e != (protocol.Event{Kind: protocol.KindAck, Cmd: 0x1F56}) {
		t.Errorf("short acknowledgement = %+v", e)
	}
}

// Measured on a real machine: the frames are those of docs/captures.
func TestStateIsInTheHandshakeAcknowledgement(t *testing.T) {
	r := newRig(t)
	r.m.StartInAuto()
	r.connect()
	r.write(protocol.StatusQuery())
	if got := fmt.Sprintf("%x", <-r.m.Notifications()); got != "580207561f1c000000c1000000000000000000000000001000410373" {
		t.Errorf("at rest: %s", got)
	}
	r.load()
	r.m.DropLink()
	if err := r.m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.wantStates("") // an armed machine does not report its state unasked
	r.write(protocol.StatusQuery())
	if got := fmt.Sprintf("%x", <-r.m.Notifications()); got != "580207561f1c000000c10000000000000000000000000010001ff8c8" {
		t.Errorf("armed: %s", got)
	}
	r.wantStates("")
}

// Run carries on from a state that a test sets, from that moment.
func TestRunGoesOnFromSetState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := fakemachine.NewClock(start, synctest.Wait)
		r := &rig{t, clock, fakemachine.New(clock, t.Errorf)}
		r.m.Set(func(b *fakemachine.Behavior) { b.BrewTime = 20 * time.Second; b.CommitPause = 3 * time.Second })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { r.m.Run(ctx); close(done) }()
		clock.Advance(time.Hour)
		r.connect()
		for _, step := range []struct {
			state byte
			lasts time.Duration
			next  string
		}{
			{0x1E, 3 * time.Second, "22"}, {0x22, 5 * time.Second, "10"}, {0x10, 15 * time.Second, "24"}, {0x24, 5 * time.Second, "01"},
		} {
			r.m.SetState(step.state)
			r.states()
			clock.Advance(step.lasts - time.Second)
			r.wantStates("")
			clock.Advance(time.Second + 200*time.Millisecond)
			r.wantStates(step.next)
		}
		cancel()
		<-done
	})
}

func TestCommitPauseWithoutRunStays(t *testing.T) {
	r := newRig(t)
	r.m.Set(func(b *fakemachine.Behavior) { b.CommitPause = time.Second })
	r.connect()
	r.load()
	r.states()
	r.write(protocol.Commit())
	r.clock.Advance(time.Hour)
	r.wantStates("1e")
}

func TestCommitAndStartOutOfPlaceDoNothing(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.write(protocol.Commit(), protocol.Start())
	r.wantStates("")
	r.load()
	r.write(protocol.Start())
	r.wantStates("01 1d 1f")
	if r.m.Starts() != 0 {
		t.Error("a brew began")
	}
}

func TestRefusalsAndSwallowedCommands(t *testing.T) {
	for _, c := range []struct {
		name   string
		set    func(*fakemachine.Behavior)
		states string
	}{
		{"no water", func(b *fakemachine.Behavior) { b.NoWater = true }, "0c"},
		{"no beans", func(b *fakemachine.Behavior) { b.NoBeans = true }, "0f"},
		{"commit swallowed", func(b *fakemachine.Behavior) { b.SwallowCommit = true }, ""},
		{"start swallowed", func(b *fakemachine.Behavior) { b.CommitWaits, b.SwallowStart = true, true }, "1e"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.m.Set(c.set)
			r.connect()
			r.load()
			r.states()
			r.write(protocol.Commit())
			if c.name == "start swallowed" {
				r.write(protocol.Start())
			}
			r.wantStates(c.states)
			if r.m.Starts() != 0 {
				t.Error("a brew began")
			}
		})
	}
}

func TestLoadIsRefusedWhenTheRatioDoesNotMatch(t *testing.T) {
	r := newRig(t)
	r.connect()
	steps, _ := protocol.LoadSteps(example())
	for i, s := range steps {
		if i == len(steps)-1 {
			f, err := protocol.Decode(s.Frame)
			if err != nil {
				t.Fatal(err)
			}
			f.Payload[len(f.Payload)-1]++
			s.Frame = protocol.Encode(f)
		}
		r.write(s.Frame)
		r.clock.Advance(s.Wait)
	}
	r.wantStates("01 1d 01")
}

func TestRushedLoadOnANewConnectionDoesNotArm(t *testing.T) {
	r := newRig(t)
	r.connect()
	frames, _ := protocol.LoadFrames(example())
	r.write(frames...)
	r.wantStates("01")
}

func presets(t *testing.T) [][]byte {
	t.Helper()
	frames, err := protocol.SavePresets(example(), example(), example())
	if err != nil {
		t.Fatal(err)
	}
	return frames
}

func TestPresets(t *testing.T) {
	r := newRig(t)
	r.connect()
	frames := presets(t)
	r.write(protocol.SetMode(false), frames[0], frames[1])
	r.wantStates("01 43")
	if r.m.Presets()[0] != nil {
		t.Error("an incomplete set was stored")
	}
	r.write(frames[2])
	r.wantStates("25 01")
	for i, p := range r.m.Presets() {
		if !bytes.Equal(p, frames[i]) {
			t.Errorf("preset %d = % x, want % x", i, p, frames[i])
		}
	}
	r.write(protocol.SetMode(true))
	r.wantStates("41")
	if !r.m.Auto() {
		t.Error("not in Auto mode")
	}
}

func TestPresetsOfAnotherCup(t *testing.T) {
	r := newRig(t)
	r.connect()
	other := example()
	other.Cup = recipe.OtherCup
	frames, err := protocol.SavePresets(example(), other, other)
	if err != nil {
		t.Fatal(err)
	}
	r.write(protocol.SetMode(false), frames[0], frames[1], frames[2])
	r.wantStates("01 43 25 01")
	for i, p := range r.m.Presets() {
		if !bytes.Equal(p, frames[i]) {
			t.Errorf("preset %d = % x, want % x", i, p, frames[i])
		}
	}
}

func TestPresetsWithBypassAndASinglePour(t *testing.T) {
	r := newRig(t)
	r.connect()
	c := example()
	c.Pours, c.Bypass = c.Pours[:1], recipe.Bypass{VolumeML: 5, TempC: 85}
	frames, err := protocol.SavePresets(example(), example(), c)
	if err != nil {
		t.Fatal(err)
	}
	r.write(protocol.SetMode(false), frames[0], frames[1], frames[2])
	r.wantStates("01 43 25 01")
	if !bytes.Equal(r.m.Presets()[2], frames[2]) {
		t.Error("it was not stored as written")
	}
}

// The program never sends these. If it did, a test would hear of it here.
func TestLoadsNobodyHasTried(t *testing.T) {
	const pour, bypass = "325c0202d300781e", "0555000000000000"
	grind := func(size, pours string) protocol.Frame {
		payload, err := hex.DecodeString("01" + size + pours + "3ca0")
		if err != nil {
			t.Fatal(err)
		}
		return protocol.Frame{Type: 1, Cmd: 0x1F41, Payload: payload}
	}
	for name, c := range map[string]struct {
		frame   protocol.Frame
		refused bool
	}{
		"two pours":   {grind("10", pour+pour), false},
		"single pour": {grind("08", pour), true},
		"bypass":      {grind("18", pour+pour+bypass), true},
		"plain dose":  {protocol.Frame{Type: 1, Cmd: 0x1FA6, Payload: []byte{1, 0, 0, 0, 0, 0, 0, 0, 0, 15, 0, 0, 0}}, false},
		"bypass dose": {protocol.Frame{Type: 1, Cmd: 0x1FA6, Payload: []byte{1, 0, 0, 0xA0, 0x40, 0, 0, 0, 0, 15, 0, 0, 0}}, true},
	} {
		var said []string
		clock := fakemachine.NewClock(start, nil)
		r := &rig{t, clock, fakemachine.New(clock, func(format string, a ...any) { said = append(said, fmt.Sprintf(format, a...)) })}
		r.connect()
		_ = r.m.Write(context.Background(), protocol.Encode(c.frame))
		if (len(said) > 0) != c.refused {
			t.Errorf("%s: said %q", name, said)
		}
	}
}

func TestIncompletePresetSetStaysStuckUntilAllThreeAreWritten(t *testing.T) {
	r := newRig(t)
	r.connect()
	frames := presets(t)
	r.m.DropAfter(2)
	r.write(frames[0], frames[1])
	r.connect()
	r.write(frames[2], protocol.StatusQuery(), protocol.SetMode(false))
	if got := r.states(); strings.Trim(got, "43 ") != "" || got == "" {
		t.Errorf("states = %q, want only 43", got)
	}
	if r.m.Presets()[0] != nil {
		t.Fatal("an incomplete set was stored")
	}
	r.write(frames...)
	if got := r.states(); !strings.HasSuffix(got, "25 01") {
		t.Errorf("states = %q, want them to end in 25 01", got)
	}
}

func TestPresetsAreRejectedInAutoMode(t *testing.T) {
	r := newRig(t)
	r.m.StartInAuto()
	r.connect()
	r.write(presets(t)...)
	r.wantStates("41 41 41")
	if r.m.Presets()[0] != nil {
		t.Error("stored in Auto mode")
	}
}

func TestFrameItCannotReadIsAFailure(t *testing.T) {
	bad := func(f protocol.Frame) []byte { return protocol.Encode(f) }
	corrupt := protocol.Commit()
	corrupt[len(corrupt)-1] ^= 1
	for name, b := range map[string][]byte{
		"checksum":        corrupt,
		"joined":          append(protocol.Commit(), protocol.Commit()...),
		"unknown command": bad(protocol.Frame{Type: protocol.TypeCommand, Cmd: 0x1234, Payload: []byte{1}}),
		"wrong type":      bad(protocol.Frame{Type: protocol.TypeDial, Cmd: 0x1F42, Payload: []byte{1}}),
		"payload":         bad(protocol.Frame{Type: protocol.TypeCommand, Cmd: 0x1F42}),
		"notification":    bad(protocol.Frame{Type: protocol.TypeNotify, Cmd: 0x1F42, Payload: []byte{1}}),
		"recipe":          bad(protocol.Frame{Type: protocol.TypeCommand, Cmd: 0x1F41, Payload: []byte{1, 8, 1, 60, 160}}),
		"preset slot":     bad(protocol.Frame{Type: protocol.TypeDial, Cmd: 0x2CF6, Payload: []byte{1, 3, 0x12, 0, 60, 160}}),
	} {
		t.Run(name, func(t *testing.T) {
			var problems int
			m := fakemachine.New(fakemachine.NewClock(start, nil), func(string, ...any) { problems++ })
			if err := m.Connect(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := m.Write(context.Background(), b); err != nil {
				t.Fatal(err)
			}
			if problems != 1 {
				t.Errorf("%d problems reported, want 1", problems)
			}
		})
	}
}

func TestOneConnection(t *testing.T) {
	r := newRig(t)
	r.connect()
	if err := r.m.Connect(context.Background()); err == nil {
		t.Error("a second connection was accepted")
	}
	if err := r.m.HoldByApp(true); err == nil {
		t.Error("the app connected while the link was held")
	}
	if err := r.m.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if err := r.m.HoldByApp(true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.m.Connect(ctx); !errors.Is(err, link.ErrNotFound) {
		t.Errorf("Connect = %v, want ErrNotFound while the app is connected", err)
	}
	r.m.HoldByApp(false)
	r.connect()
}

func TestConnectScansUntilTheMachineIsOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := fakemachine.New(fakemachine.NewClock(start, synctest.Wait), t.Errorf)
		m.PowerOff()
		done := make(chan error, 1)
		go func() { done <- m.Connect(context.Background()) }()
		synctest.Wait()
		if len(done) != 0 {
			t.Fatal("Connect returned with the machine off")
		}
		m.PowerOn()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestFaults(t *testing.T) {
	r := newRig(t)
	if err := r.m.Write(context.Background(), protocol.Commit()); !errors.Is(err, link.ErrNotConnected) {
		t.Errorf("Write = %v, want ErrNotConnected", err)
	}
	r.connect()
	r.m.FailNextWrite()
	if err := r.m.Write(context.Background(), protocol.Commit()); err == nil {
		t.Error("the write did not fail")
	}
	if n := len(r.m.Frames()); n != 0 {
		t.Errorf("%d frames received, want 0", n)
	}
	r.load()
	r.states()
	r.m.DropAfter(1)
	r.write(protocol.Commit())
	if _, open := <-r.m.Notifications(); open {
		t.Error("the answer arrived although the link dropped")
	}
	if r.m.Starts() != 1 {
		t.Error("the machine did not act on the frame it received")
	}

	r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
	r.connect()
	r.write(protocol.StatusQuery())
	r.wantStates("")
	r.m.PowerOff()
	if _, open := <-r.m.Notifications(); open {
		t.Error("still connected with the power off")
	}
}

func TestMuteAndJoined(t *testing.T) {
	r := newRig(t)
	r.m.Set(func(b *fakemachine.Behavior) { b.Joined = true })
	r.connect()
	r.write(protocol.StatusQuery())
	if n := len(protocol.Split(<-r.m.Notifications())); n != 4 {
		t.Errorf("%d frames in the packet, want 4", n)
	}
	r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
	r.write(protocol.StatusQuery())
	if got := r.events(); len(got) != 0 {
		t.Errorf("a mute machine sent %v", got)
	}
}

func TestRunPlaysABrew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := fakemachine.NewClock(start, synctest.Wait)
		r := &rig{t, clock, fakemachine.New(clock, t.Errorf)}
		r.m.Set(func(b *fakemachine.Behavior) { b.CommitPause = time.Second; b.BrewTime = 20 * time.Second })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { r.m.Run(ctx); close(done) }()
		r.connect()
		r.load()
		r.events()
		r.write(protocol.Commit())
		clock.Advance(500 * time.Millisecond)
		r.wantStates("1e") // it goes on by itself a moment later
		var states []byte
		var water, coffee []float64
		for range 30 {
			clock.Advance(time.Second)
			for _, e := range r.events() {
				switch e.Kind {
				case protocol.KindState:
					states = append(states, e.Raw)
				case protocol.KindWaterWeight:
					water = append(water, e.WaterG)
				case protocol.KindCupWeight:
					coffee = append(coffee, e.CoffeeG)
				}
			}
		}
		if want := []byte{0x22, 0x10, 0x24, 0x01}; !bytes.Equal(states, want) {
			t.Errorf("states = % x, want % x", states, want)
		}
		if len(water) < 200 {
			t.Errorf("%d water weights, want about ten a second", len(water))
		}
		if got := slices.Max(water); got < 239 || got > 241 {
			t.Errorf("water reached %.1f g, want 240", got)
		}
		if got := slices.Max(coffee); got < 200 || got > 220 {
			t.Errorf("coffee reached %.1f g, want 210", got)
		}
		cancel()
		<-done
	})
}

func TestClock(t *testing.T) {
	c := fakemachine.NewClock(start, nil)
	a, b, stopped := c.NewTimer(2*time.Second), c.NewTimer(time.Second), c.NewTimer(time.Second)
	if !stopped.Stop() || stopped.Stop() {
		t.Error("Stop must report whether it stopped the timer")
	}
	c.Advance(time.Second)
	if len(a.C()) != 0 || len(b.C()) != 1 || len(stopped.C()) != 0 {
		t.Error("the wrong timers fired")
	}
	c.Advance(time.Hour)
	if at := <-a.C(); !at.Equal(start.Add(2 * time.Second)) {
		t.Errorf("fired at %v", at)
	}
	if got := c.Now(); !got.Equal(start.Add(time.Hour + time.Second)) {
		t.Errorf("now = %v", got)
	}
}

func TestSessionLoading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := fakemachine.NewClock(start, synctest.Wait)
		r := &rig{t, clock, fakemachine.New(clock, t.Errorf)}
		r.connect()
		ctx, cancel := context.WithCancel(context.Background())
		played := make(chan struct{})
		go func() { r.m.Run(ctx); close(played) }()
		defer func() { cancel(); <-played }()
		synctest.Wait()

		r.write(protocol.SessionStart())
		clock.Advance(5 * time.Second)
		r.wantStates("") // only if asked for

		r.m.Set(func(b *fakemachine.Behavior) { b.SessionLoading = true })
		r.write(protocol.SessionStart())
		clock.Advance(1200 * time.Millisecond)
		r.wantStates("")
		clock.Advance(200 * time.Millisecond)
		r.wantStates("1d")
		clock.Advance(800 * time.Millisecond)
		r.wantStates("")
		clock.Advance(200 * time.Millisecond)
		r.wantStates("01")

		r.m.Set(func(b *fakemachine.Behavior) { b.LoadingAfter, b.RestAfter = 3*time.Second, 4*time.Second })
		r.write(protocol.SessionStart())
		clock.Advance(2900 * time.Millisecond)
		r.wantStates("")
		clock.Advance(1200 * time.Millisecond)
		r.wantStates("1d 01")

		r.write(protocol.SessionStart()) // a lost link takes them with it
		r.m.DropLink()
		r.connect()
		clock.Advance(5 * time.Second)
		r.wantStates("")
	})
}
