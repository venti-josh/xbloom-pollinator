package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const cmdSession, cmdQuery = 0x1FA4, 0x1F56

func (r *rig) rest() {
	r.m.Rest()
	r.wantState(protocol.Resting)
}

func (r *rig) sleep() {
	r.m.Sleep()
	r.wantState(protocol.Asleep)
}

// leftAlone calls test with a resting and with a sleeping machine.
func leftAlone(t *testing.T, test func(r *rig, lieDown func())) {
	t.Helper()
	for _, name := range []string{"resting", "asleep"} {
		t.Run(name, func(t *testing.T) {
			connected(t, func(r *rig) {
				lieDown := r.rest
				if name == "asleep" {
					lieDown = r.sleep
				}
				lieDown()
				test(r, lieDown)
			})
		})
	}
}

// writes are the two calls that wake the machine.
var writes = map[string]func(r *rig) *call{
	"brew": func(r *rig) *call { return r.brew("one") },
	"dial": func(r *rig) *call { return r.put("one", "two", "three") },
}

// eachWrite is leftAlone for both of them.
func eachWrite(t *testing.T, test func(r *rig, write func(r *rig) *call)) {
	t.Helper()
	for name, write := range writes {
		t.Run(name, func(t *testing.T) { leftAlone(t, func(r *rig, _ func()) { test(r, write) }) })
	}
}

// wantOnlyWoken checks that the machine received nothing but the frames that
// wake it, once, and cancels.
func (r *rig) wantOnlyWoken(from, cancels int) {
	r.Helper()
	synctest.Wait()
	want := []uint16{cmdSession, cmdQuery}
	for range cancels {
		want = append(want, cmdCancel)
	}
	if got := r.codes(from); !slices.Equal(got, want) {
		r.Fatalf("sent %#04x, want %#04x", got, want)
	}
	if _, ok := r.s.Activity(); ok {
		r.Fatal("a refusal is not an activity")
	}
}

func TestBrewWakesTheMachine(t *testing.T) {
	leftAlone(t, func(r *rig, _ func()) {
		before := len(r.m.Frames())
		r.clock.Advance(time.Hour)
		token := r.token("one")
		r.s.Activity()
		r.s.MayBeLoaded()
		r.s.Dial()
		if n := len(r.m.Frames()); n != before {
			t.Fatalf("sent %#04x without a brew", r.codes(before))
		}
		brew := func(confirmed bool, author string) *call {
			return r.begin(func() error { return r.s.Brew(context.Background(), "one", token, confirmed, author) })
		}
		brew(false, "owner").want(ErrNotConfirmed)
		if n := len(r.m.Frames()); n != before {
			t.Fatalf("sent %#04x without consent", r.codes(before))
		}
		brew(true, "owner").want(nil)
		got := r.codes(before)
		if want := []uint16{cmdSession, cmdQuery, cmdSession, cmdQuery, 0x1FA6, 0x1FA8, cmdRecipe, cmdCommit}; !slices.Equal(got, want) {
			t.Fatalf("sent %#04x, want %#04x", got, want)
		}
		f := r.m.Frames()[before:]
		if a, b := f[1].At.Sub(f[0].At), f[2].At.Sub(f[1].At); a != 500*time.Millisecond || b != 2*time.Second {
			t.Errorf("pauses of %v and %v", a, b)
		}
		brew(true, "owner").want(ErrBadToken)
		if r.m.Starts() != 1 {
			t.Fatalf("%d starts", r.m.Starts())
		}
	})
}

func TestNothingWakesWithoutConsent(t *testing.T) {
	leftAlone(t, func(r *rig, _ func()) {
		before := len(r.m.Frames())
		must(t, r.s.SetSettings(Settings{}))
		token := r.token("one")
		r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "agent:x") }).want(ErrAgentStartOff)
		r.begin(func() error { return r.s.Brew(context.Background(), "one", "nonsense", true, "owner") }).want(ErrBadToken)
		r.put("missing", "one", "two").want(ErrNoRecipe)
		if sent := r.codes(before); len(sent) != 0 {
			t.Fatalf("sent %#04x", sent)
		}
	})
}

func TestPutOnDialWakesTheMachine(t *testing.T) {
	leftAlone(t, func(r *rig, _ func()) {
		before := len(r.m.Frames())
		r.put("one", "two", "three").want(nil)
		if got, want := r.codes(before), []uint16{cmdSession, cmdQuery, cmdSession, cmdMode, cmdPreset, cmdPreset, cmdPreset, cmdMode}; !slices.Equal(got, want) {
			t.Fatalf("sent %#04x, want %#04x", got, want)
		}
		r.wantPresets("one", "two", "three")
		r.wantDial(false, "one", "two", "three")
		if !r.m.Auto() {
			t.Fatal("left in Pro mode")
		}
	})
}

// After a session start the real machine may show Loading for a second. The owner
// shows that once a recipe has been sent on the connection.
func TestLoadingWhileTheMachineWakes(t *testing.T) {
	for name, write := range writes {
		for _, late := range []time.Duration{0, 2 * time.Second} {
			t.Run(name, func(t *testing.T) {
				leftAlone(t, func(r *rig, lieDown func()) {
					r.setState(0x41)
					if late == 0 {
						r.echoes(0, 0)
					} else {
						r.echoes(late, late+time.Second)
					}
					r.brewed()
					lieDown()
					commits, _, _ := r.sent()
					write(r).want(nil)
					if now, _, _ := r.sent(); name == "brew" && now != commits+1 {
						t.Fatalf("%d commits", now-commits)
					}
				})
			})
		}
	}
	t.Run("without end", func(t *testing.T) {
		leftAlone(t, func(r *rig, lieDown func()) {
			r.setState(0x41)
			r.brewedUnplayed()
			lieDown()
			r.filter(func(b []byte) [][]byte {
				if stateOf(b) == 0x41 {
					return [][]byte{stateReport(0x1D)}
				}
				return [][]byte{b}
			})
			before := len(r.m.Frames())
			r.brew("one").want(ErrNotReady)
			if got := r.codes(before); !slices.Equal(got, []uint16{cmdSession, cmdQuery}) {
				t.Fatalf("sent %#04x", got)
			}
		})
	})
}

func TestAMachineThatDoesNotWake(t *testing.T) {
	for name, asleep := range map[string]func(*fakemachine.Behavior){
		"at all":      func(b *fakemachine.Behavior) { b.StaysAsleep = true },
		"silent":      func(b *fakemachine.Behavior) { b.Mute = true },
		"by a report": func(b *fakemachine.Behavior) { b.NoStateReport = true },
	} {
		t.Run(name, func(t *testing.T) {
			eachWrite(t, func(r *rig, write func(r *rig) *call) {
				r.set(asleep)
				before := len(r.m.Frames())
				c := write(r)
				c.want(ErrNotReady)
				if !strings.Contains(c.err.Error(), "did not wake") {
					t.Fatalf("message = %q", c.err)
				}
				r.wantOnlyWoken(before, 0)
				r.set(func(b *fakemachine.Behavior) { *b = fakemachine.Behavior{} })
				write(r).want(nil) // and the next try can
			})
		})
	}
}

// What it was doing, or someone does to it, comes out as it wakes.
func TestAMachineThatWakesBusy(t *testing.T) {
	for code, says := range map[byte]string{0x1F: "already loaded", 0x22: "brewing", 0x1E: "about to brew", 0x24: "Lift the cup", 0x0C: "water", 0x77: "not said"} {
		eachWrite(t, func(r *rig, write func(r *rig) *call) {
			lieDown := r.rest
			if r.o.Status().Machine.State == protocol.Asleep {
				lieDown = r.sleep
			}
			r.setState(code)
			lieDown()
			before := len(r.m.Frames())
			c := write(r)
			c.want(ErrNotReady)
			if !strings.Contains(c.err.Error(), says) {
				t.Fatalf("%#02x: message = %q, want %q in it", code, c.err, says)
			}
			r.wantOnlyWoken(before, 0)
		})
		// It is at rest first and again: still not a machine to send to.
		eachWrite(t, func(r *rig, write func(r *rig) *call) {
			before := len(r.m.Frames())
			c := write(r)
			r.clock.Advance(time.Second)
			r.wantState(protocol.AutoSelector)
			r.setState(code)
			r.setState(0x41)
			c.want(ErrNotReady)
			r.wantOnlyWoken(before, 0)
		})
	}
}

// The machine doesn't answer the cancel, but got no recipe and was last at rest.
func TestCancelWhileTheMachineStaysSilent(t *testing.T) {
	eachWrite(t, func(r *rig, write func(r *rig) *call) {
		r.set(func(b *fakemachine.Behavior) { b.StaysAsleep, b.Mute = true, true })
		before := len(r.m.Frames())
		c := write(r)
		r.clock.Advance(time.Second)
		r.cancel().want(nil)
		c.want(ErrCancelled)
		cancels := 0
		for _, cmd := range r.codes(before) {
			if cmd == cmdCancel {
				cancels++
			}
		}
		if cancels != 1 {
			t.Fatalf("sent %#04x, want one cancel", r.codes(before))
		}
	})
}

func TestCancelWhileTheMachineWakes(t *testing.T) {
	for _, after := range []time.Duration{0, 300 * time.Millisecond, 700 * time.Millisecond, 2400 * time.Millisecond} {
		eachWrite(t, func(r *rig, write func(r *rig) *call) {
			before := len(r.m.Frames())
			c := write(r)
			r.clock.Advance(after)
			stop := r.cancel()
			c.want(ErrCancelled)
			stop.wait()
			r.clock.Advance(time.Minute)
			for _, cmd := range r.codes(before) {
				if cmd != cmdSession && cmd != cmdQuery && cmd != cmdCancel {
					t.Fatalf("sent %#04x", r.codes(before))
				}
			}
			if stop.err != nil {
				t.Fatalf("cancel after %v = %v, though no recipe was sent", after, stop.err)
			}
			if text := c.err.Error(); !strings.Contains(text, "No recipe was sent") && !strings.Contains(text, "were not changed") {
				t.Fatalf("message = %q", text)
			}
		})
	}
	// The caller goes away, or the service is stopped.
	for name, write := range map[string]func(r *rig, ctx context.Context) error{
		"brew": func(r *rig, ctx context.Context) error { return r.s.Brew(ctx, "one", r.token("one"), true, "owner") },
		"dial": func(r *rig, ctx context.Context) error {
			return r.s.PutOnDial(ctx, [3]string{"one", "two", "three"}, "owner")
		},
	} {
		t.Run(name, func(t *testing.T) {
			leftAlone(t, func(r *rig, _ func()) {
				before := len(r.m.Frames())
				ctx, leave := context.WithCancel(context.Background())
				c := r.begin(func() error { return write(r, ctx) })
				r.clock.Advance(time.Second)
				leave()
				c.want(ErrCancelled)
				r.wantOnlyWoken(before, 0)
			})
			leftAlone(t, func(r *rig, _ func()) {
				before := len(r.m.Frames())
				c := r.begin(func() error { return write(r, context.Background()) })
				r.clock.Advance(time.Second)
				r.stop()
				r.stop = func() {}
				c.want(ErrClosed)
				r.wantOnlyWoken(before, 0)
			})
		})
	}
}

func TestTheLinkIsLostWhileTheMachineWakes(t *testing.T) {
	for frame := 1; frame <= 2; frame++ {
		eachWrite(t, func(r *rig, write func(r *rig) *call) {
			before := len(r.m.Frames())
			r.m.DropAfter(frame)
			c := write(r)
			c.want(ErrLinkLost)
			if strings.Contains(c.err.Error(), "may still be loaded") {
				t.Fatalf("message = %q", c.err)
			}
			r.clock.Advance(time.Minute) // connected again
			for _, cmd := range r.codes(before) {
				if cmd != cmdSession && cmd != cmdQuery {
					t.Fatalf("sent %#04x", r.codes(before))
				}
			}
			r.wantLoaded(false)
		})
	}
	eachWrite(t, func(r *rig, write func(r *rig) *call) { // after the last frame
		before := len(r.m.Frames())
		c := write(r)
		r.clock.Advance(time.Second)
		r.m.DropLink()
		c.want(ErrLinkLost)
		if n := count(r.codes(before), cmdQuery); n > 2 || len(r.codes(before)) > 4 { // two are the owner's own
			t.Fatalf("sent %#04x", r.codes(before))
		}
		if _, ok := r.s.Activity(); ok {
			t.Fatal("a refusal is not an activity")
		}
	})
}

func TestJunkWhileTheMachineWakes(t *testing.T) {
	eachWrite(t, func(r *rig, write func(r *rig) *call) {
		r.m.Junk()
		c := write(r)
		r.m.Junk()
		r.clock.Advance(time.Second)
		r.m.Junk()
		c.want(nil)
	})
}

// A rest alone does not say what became of a recipe, and such a machine is not
// woken. A cancel that it acknowledges does.
func TestARecipeThatMayBeLoadedInARestingMachine(t *testing.T) {
	silenced(t, func(r *rig) {
		r.mute(false)
		r.rest()
		r.clock.Advance(time.Hour)
		r.refusesAll()
		r.cancel().want(nil)
		r.wantLoaded(false)
		r.brew("two").want(nil)
	})
	silenced(t, func(r *rig) {
		r.mute(false)
		r.sleep()
		r.clock.Advance(time.Hour)
		r.refusesAll()
		r.cancel().want(ErrCancelUnconfirmed) // it does not hear it
		r.refusesAll()
	})
}

// It pours no more when it rests, but that has to hold like any other rest.
func TestABrewThatEndsInARest(t *testing.T) {
	for _, lieDown := range []func(*rig){(*rig).rest, (*rig).sleep} {
		connected(t, func(r *rig) {
			r.brew("one").want(nil)
			r.clock.Advance(time.Second)
			lieDown(r)
			if a := r.wantOutcome(Running); a.Detail == "" {
				t.Fatal("no doubt")
			}
			before := len(r.m.Frames())
			r.brew("one").want(ErrNotReady)
			if sent := r.codes(before); len(sent) != 0 {
				t.Fatalf("sent %#04x", sent)
			}
			r.clock.Advance(31 * time.Second)
			r.wantOutcome(Unknown)
		})
		connected(t, func(r *rig) {
			r.setState(0x22)
			r.m.DropLink()
			r.connect()
			lieDown(r)
			if _, pouring := r.s.MayBePouring(); !pouring {
				t.Fatal("no doubt")
			}
			r.clock.Advance(29 * time.Second)
			r.brew("one").want(ErrNotReady)
			r.clock.Advance(2 * time.Second)
			if _, pouring := r.s.MayBePouring(); pouring {
				t.Fatal("still in doubt")
			}
		})
	}
}

func TestCancelAndReleaseOfARestingMachine(t *testing.T) {
	leftAlone(t, func(r *rig, _ func()) {
		before := len(r.m.Frames())
		asleep := r.o.Status().Machine.State == protocol.Asleep
		if err := r.cancel().wait(); (err != nil) != asleep {
			t.Fatalf("cancel = %v", err)
		}
		if count(r.codes(before), cmdSession) != 0 {
			t.Fatal("a cancel woke it")
		}
		must(t, r.s.Release())
		synctest.Wait()
		if l := r.o.Status().Link; l != link.Released {
			t.Fatalf("link = %v", l)
		}
	})
}

// A recipe that went out before, or a machine that was busy as it went to rest,
// is not cleared by a cancel that nobody acknowledged.
func TestAnUnconfirmedCancelStaysOne(t *testing.T) {
	connected(t, func(r *rig) { // the recipe is out
		c := r.brew("one")
		for count(r.codes(0), cmdRecipe) == 0 {
			r.clock.Advance(50 * time.Millisecond)
			if len(r.m.Frames()) == handshakes+4 {
				r.mute(true)
			}
		}
		r.cancel().want(ErrCancelUnconfirmed)
		c.want(ErrCancelled)
	})
	for _, code := range []byte{0x1F, 0x10, 0x0C} {
		eachWrite(t, func(r *rig, write func(r *rig) *call) {
			lieDown := r.lieDown()
			r.setState(code)
			lieDown()
			r.set(func(b *fakemachine.Behavior) { b.Mute = true })
			c := write(r)
			r.cancel().want(ErrCancelUnconfirmed)
			c.want(ErrCancelled)
		})
		eachWrite(t, func(r *rig, write func(r *rig) *call) { // and the link goes
			lieDown := r.lieDown()
			r.setState(code)
			lieDown()
			c := write(r)
			r.set(func(b *fakemachine.Behavior) { b.Mute = true })
			stop := r.cancel()
			r.m.DropLink()
			if stop.wait() == nil {
				t.Fatal("confirmed without the machine")
			}
			c.want(ErrCancelled)
		})
		connected(t, func(r *rig) { // it takes the cancel, and says nothing more
			r.setState(code)
			r.rest()
			r.filter(lose(0x41))
			r.cancel().want(ErrCancelUnconfirmed)
			r.filter(nil)
			r.setState(0x41)
			r.cancel().want(nil)
		})
	}
}

// Nobody hears that the machine took the cancel, and then someone uses it: what
// was so when Cancel was pressed says nothing any more.
func TestSomeoneAtTheMachineDuringACancel(t *testing.T) {
	for _, code := range []byte{0x22, 0x1F} {
		for _, after := range []time.Duration{100 * time.Millisecond, time.Second} {
			for _, end := range []string{"drops", "stays", "stays, no rest"} {
				t.Run(fmt.Sprintf("%#02x, %v, link %s", code, after, end), func(t *testing.T) {
					eachWrite(t, func(r *rig, write func(r *rig) *call) {
						silent := lose()
						if end == "stays, no rest" {
							silent = lose(0x41)
						}
						r.filter(func(b []byte) [][]byte {
							if commandCode(b) == cmdCancel {
								return nil
							}
							return silent(b)
						})
						c := write(r)
						r.clock.Advance(after)
						stop := r.cancel()
						c.want(ErrCancelled)
						r.clock.Advance(time.Second)
						r.setState(code)
						if end == "drops" {
							r.m.DropLink()
							stop.want(ErrCancelUnconfirmed)
							r.wantSent(0, 0, 1)
							return
						}
						if end == "stays" {
							stop.want(nil) // the second one brings it to rest
							r.wantState(protocol.AutoSelector)
						} else {
							stop.want(ErrCancelUnconfirmed)
						}
						r.wantSent(0, 0, 2)
						if r.m.Brewing() {
							t.Fatal("it brews on")
						}
					})
				})
			}
		}
	}
}

const handshakes = 2 // frames of a new connection

// lieDown is how the machine went to rest.
func (r *rig) lieDown() func() {
	if r.o.Status().Machine.State == protocol.Asleep {
		return r.sleep
	}
	return r.rest
}

// The machine goes to rest between the first frames of a write and what counts.
func TestARestDuringAWrite(t *testing.T) {
	stays := func(b *fakemachine.Behavior) { b.StaysAsleep = true }
	for _, lieDown := range []func(*fakemachine.Machine){(*fakemachine.Machine).Rest, (*fakemachine.Machine).Sleep} {
		connected(t, func(r *rig) {
			r.set(stays)
			c := r.brew("one")
			r.clock.Advance(100 * time.Millisecond)
			lieDown(r.m)
			c.want(ErrNotReady)
			if !strings.Contains(c.err.Error(), "did not wake") {
				t.Fatalf("message = %q", c.err)
			}
			if n := count(r.codes(0), cmdRecipe); n != 0 {
				t.Fatal("a recipe was sent")
			}
			r.wantOutcome(Refused)
			r.wantLoaded(false)
			r.wantSent(0, 0, 0)
		})
		for _, at := range []time.Duration{100 * time.Millisecond, 900 * time.Millisecond, 1400 * time.Millisecond} {
			connected(t, func(r *rig) {
				r.set(stays)
				c := r.put("one", "two", "three")
				r.clock.Advance(at)
				lieDown(r.m)
				err := c.wait()
				if n := count(r.codes(0), cmdPreset); n != 0 {
					t.Fatalf("%d presets sent", n)
				}
				if err == nil || strings.Contains(err.Error(), "Someone") {
					t.Fatalf("err = %v", err)
				}
				r.wantDial(false, "", "", "")
			})
		}
	}
}

// Of a machine whose rest was only read from the handshake, the next handshake
// may say that it is ready. That is not a report.
func TestAnInferredRestNeedsAReport(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		first := true
		r.filter(func(b []byte) [][]byte {
			if f, err := protocol.Decode(b); err == nil && f.Cmd == cmdQuery && first {
				first = false
				f.Payload[len(f.Payload)-1] = 0x0A
				return [][]byte{protocol.Encode(f)}
			}
			return [][]byte{b}
		})
		r.m.DropLink()
		r.connect()
		r.wantState(protocol.Resting)
		before := len(r.m.Frames())
		r.brew("one").want(ErrNotReady)
		if st := r.o.Status(); st.Machine.State != protocol.AutoSelector || !st.StateInferred {
			t.Fatalf("status = %+v", st)
		}
		r.wantOnlyWoken(before, 0)
	})
}

// The connection that the machine was seen on is the one that it is woken on.
func TestWakingIsForOneConnection(t *testing.T) {
	connected(t, func(r *rig) {
		r.sleep()
		seen := r.o.Status()
		r.m.DropLink()
		r.connect()
		r.sleep()
		before := len(r.m.Frames())
		o, err := r.s.begin(KindBrew)
		must(t, err)
		c := r.begin(func() error { _, err := r.s.wake(context.Background(), o, seen); return err })
		c.want(ErrLinkLost)
		r.s.end(o)
		if sent := r.codes(before); len(sent) != 0 {
			t.Fatalf("sent %#04x", sent)
		}
	})
	eachWrite(t, func(r *rig, write func(r *rig) *call) { // both frames are out, and no report has come
		r.set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		c := write(r)
		r.clock.Advance(4 * time.Second)
		if !c.running() {
			t.Fatalf("over already: %v", c.err)
		}
		r.m.DropLink()
		c.want(ErrLinkLost)
	})
}

// Whoever asked is gone, so not even the second frame goes out.
func TestNobodyWaitsForTheMachineToWake(t *testing.T) {
	for name, end := range map[string]struct {
		how  func(r *rig, leave func())
		want error
	}{
		"the caller leaves":  {func(_ *rig, leave func()) { leave() }, ErrCancelled},
		"the service closes": {func(r *rig, _ func()) { r.stop(); r.stop = func() {} }, ErrClosed},
	} {
		t.Run(name, func(t *testing.T) {
			leftAlone(t, func(r *rig, _ func()) {
				before := len(r.m.Frames())
				ctx, leave := context.WithCancel(context.Background())
				defer leave()
				c := r.begin(func() error { return r.s.PutOnDial(ctx, [3]string{"one", "two", "three"}, "owner") })
				r.clock.Advance(100 * time.Millisecond)
				end.how(r, leave)
				c.want(end.want)
				if got := r.codes(before); !slices.Equal(got, []uint16{cmdSession}) {
					t.Fatalf("sent %#04x", got)
				}
			})
		})
	}
}

// That it rests is no answer to a cancel.
func TestARestIsNoAnswerToACancel(t *testing.T) {
	leftAlone(t, func(r *rig, _ func()) {
		r.setState(0x41)
		r.rest()
		r.filter(func(b []byte) [][]byte {
			if f, err := protocol.Decode(b); err == nil && f.Cmd == cmdCancel {
				return [][]byte{stateReport(0x0A)}
			}
			return [][]byte{b}
		})
		r.cancel().want(ErrCancelUnconfirmed)
	})
}

func TestUnderway(t *testing.T) {
	want := func(r *rig, kind Kind) {
		r.Helper()
		if got := r.s.Underway(); got != kind {
			r.Fatalf("underway = %q, want %q", got, kind)
		}
	}
	for name, kind := range map[string]Kind{"brew": KindBrew, "dial": KindDial} {
		leftAlone(t, func(r *rig, _ func()) {
			want(r, "")
			c := writes[name](r)
			r.clock.Advance(time.Second)
			want(r, kind)
			c.want(nil)
			want(r, "")
			o, err := r.s.begin(kindRelease)
			must(t, err)
			want(r, "")
			r.s.end(o)
		})
	}
}
