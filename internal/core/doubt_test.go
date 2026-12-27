package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// stray begins a brew whose first Brewing is followed by a resting state that is
// not true. The machine grinds in silence for 25 s and is ready after 100 s.
func stray(t *testing.T, code byte, test func(r *rig)) {
	t.Helper()
	connected(t, func(r *rig) {
		r.filter(func(b []byte) [][]byte {
			if stateOf(b) == 0x22 {
				return [][]byte{b, stateReport(code)}
			}
			return [][]byte{b}
		})
		r.set(func(b *fakemachine.Behavior) { b.BrewTime = 100 * time.Second })
		r.play()
		r.brew("one").want(nil)
		synctest.Wait()
		if st := r.o.Status().Machine; st.Raw != code {
			t.Fatalf("state = %#02x, want the stray %#02x", st.Raw, code)
		}
		test(r)
	})
}

func TestAStrayRestDoesNotFreeTheMachine(t *testing.T) {
	refused := func(r *rig, c *call) {
		r.Helper()
		c.want(ErrNotReady)
		if !strings.Contains(c.err.Error(), "may still be brewing") {
			r.Fatalf("message = %q", c.err)
		}
	}
	for _, code := range []byte{0x41, 0x01} {
		for name, call := range map[string]func(r *rig){
			"release": func(r *rig) {
				wantErr(r.T, r.s.Release(), ErrBusy)
				r.wantReleased(false)
			},
			"dial": func(r *rig) { refused(r, r.put("one", "two", "three")) },
			"brew": func(r *rig) { refused(r, r.brew("two")) },
		} {
			// In the silence, and near its end.
			for _, after := range []time.Duration{0, 24 * time.Second} {
				t.Run(fmt.Sprintf("%#02x %s after %v", code, name, after), func(t *testing.T) {
					stray(t, code, func(r *rig) {
						r.clock.Advance(after)
						before := len(r.m.Frames())
						call(r)
						r.clock.Advance(time.Second)
						if sent := r.codes(before); len(sent) != 0 {
							t.Fatalf("sent %#04x into a brew", sent)
						}
						if a := r.wantOutcome(Running); after == 0 && !strings.Contains(a.Detail, "may still be brewing") {
							t.Fatalf("detail = %q", a.Detail)
						}
						r.clock.Advance(30 * time.Second)
						r.wantState(protocol.Brewing)
						if a := r.wantOutcome(Running); a.Detail != "" {
							t.Fatalf("detail = %q", a.Detail)
						}
						r.clock.Advance(80 * time.Second)
						r.wantOutcome(Done)
						r.wantSent(1, 0, 0)
						if r.m.Starts() != 1 {
							t.Fatalf("%d starts", r.m.Starts())
						}
					})
				})
			}
		}
	}
}

func TestCancelAfterAStrayRest(t *testing.T) {
	for _, code := range []byte{0x41, 0x01} {
		stray(t, code, func(r *rig) {
			r.cancel().want(nil)
			r.wantSent(1, 0, 1)
			r.wantOutcome(Cancelled)
			r.brew("two").want(nil) // free at once
		})
		// Without a state after the acknowledgement, the old one is no answer.
		stray(t, code, func(r *rig) {
			r.filter(lose(0x41, 0x01))
			c := r.cancel()
			r.clock.Advance(2 * time.Second)
			if !c.running() {
				t.Fatalf("cancel returned %v on the old state", c.err)
			}
			r.wantOutcome(Running)
			c.want(nil)
			r.wantOutcome(Cancelled)
		})
		// A machine that does not answer is not free.
		stray(t, code, func(r *rig) {
			r.set(func(b *fakemachine.Behavior) { b.Mute = true })
			r.cancel().want(ErrCancelUnconfirmed)
			r.wantOutcome(Running)
			wantErr(t, r.s.Release(), ErrBusy)
		})
	}
}

func TestStoppedByHandAtTheMachine(t *testing.T) {
	for _, code := range []byte{0x41, 0x01} {
		connected(t, func(r *rig) {
			r.brew("one").want(nil)
			r.setState(0x10)
			r.clock.Advance(20 * time.Second)
			r.setState(code)
			token := r.token("two")
			brew := func() error { return r.s.Brew(context.Background(), "two", token, true, "owner") }
			before := len(r.m.Frames())
			r.clock.Advance(29 * time.Second)
			r.wantOutcome(Running)
			r.put("one", "two", "three").want(ErrNotReady)
			wantErr(t, brew(), ErrNotReady)
			if sent := r.codes(before); len(sent) != 0 {
				t.Fatalf("sent %#04x", sent)
			}
			r.clock.Advance(2 * time.Second)
			a := r.wantOutcome(Unknown)
			if !strings.Contains(a.Detail, "did not confirm") || a.Ended.Sub(a.Started) > 40*time.Second {
				t.Fatalf("activity = %+v", a)
			}
			r.begin(brew).want(nil) // the doubt did not use up the token
			wantErr(t, brew(), ErrBadToken)
		})
	}
}

func TestABrewingReportEndsTheDoubt(t *testing.T) {
	connected(t, func(r *rig) {
		r.brew("one").want(nil)
		for range 4 {
			r.setState(0x41)
			r.clock.Advance(20 * time.Second)
			r.setState(0x10)
			r.clock.Advance(time.Second)
			r.wantOutcome(Running)
		}
		r.setState(0x41)
		r.clock.Advance(29 * time.Second)
		r.wantOutcome(Running)
		r.clock.Advance(2 * time.Second)
		r.wantOutcome(Unknown)
	})
	for code, want := range map[byte]Outcome{0x24: Done, 0x0C: Refused} { // these end it at once
		connected(t, func(r *rig) {
			r.brew("one").want(nil)
			r.setState(0x41)
			r.wantOutcome(Running)
			r.setState(code)
			r.wantOutcome(want)
		})
	}
	connected(t, func(r *rig) {
		r.brew("one").want(nil)
		r.setState(0x41)
		r.m.DropLink()
		r.wantOutcome(LinkLost)
	})
}

func TestAFinishedBrewFreesTheMachineAtOnce(t *testing.T) {
	for name, end := range map[string]func(r *rig){
		"ready": func(r *rig) {
			r.clock.Advance(10 * time.Second)
			r.setState(0x24)
			r.setState(0x41)
		},
		"full time": func(r *rig) {
			r.clock.Advance(146 * time.Second)
			r.setState(0x41)
		},
	} {
		for next, call := range map[string]func(r *rig){
			"brew":    func(r *rig) { r.brew("two").want(nil) },
			"dial":    func(r *rig) { r.put("one", "two", "three").want(nil) },
			"release": func(r *rig) { must(r.T, r.s.Release()) },
		} {
			t.Run(name+" "+next, func(t *testing.T) {
				connected(t, func(r *rig) {
					r.brew("one").want(nil)
					end(r)
					r.wantOutcome(Done)
					call(r)
				})
			})
		}
	}
}

// What the service did is not kept over a restart. What the machine says on the
// new connection decides then.
func TestRestartDuringTheDoubt(t *testing.T) {
	stray(t, 0x41, func(r *rig) {
		r.filter(nil)
		r.boot() // the machine brews on
		r.connect()
		if _, ok := r.s.Activity(); ok {
			t.Fatal("an activity is known")
		}
		r.wantState(protocol.Brewing)
		before := len(r.m.Frames())
		r.brew("two").want(ErrNotReady)
		r.put("one", "two", "three").want(ErrNotReady)
		wantErr(t, r.s.Release(), ErrBusy)
		if sent := r.codes(before); len(sent) != 0 {
			t.Fatalf("sent %#04x", sent)
		}
	})
}

// The last look before the first frame, for a doubt that began after the first.
func TestNothingStartsOverABrewInDoubt(t *testing.T) {
	connected(t, func(r *rig) {
		r.brew("one").want(nil)
		r.setState(0x41)
		o, err := r.s.begin(KindBrew)
		must(t, err)
		defer r.s.end(o)
		if a, err := r.s.startActivity(o, Activity{Kind: KindBrew, RecipeID: "two"}); a != nil || err != errInDoubt {
			t.Fatalf("startActivity = %v, %v", a, err)
		}
		if a := r.wantOutcome(Running); a.RecipeID != "one" {
			t.Fatalf("activity = %+v", a)
		}
	})
}
