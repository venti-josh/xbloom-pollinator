package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func (r *rig) mute(on bool) { r.set(func(b *fakemachine.Behavior) { b.Mute = on }) }

// sent counts the commits, starts and cancels the machine received.
func (r *rig) sent() (commits, starts, cancels int) {
	all := r.codes(0)
	return count(all, cmdCommit), count(all, cmdStart), count(all, cmdCancel)
}

func (r *rig) wantLoaded(want bool) {
	r.Helper()
	r.clock.Advance(0)
	if got := r.s.MayBeLoaded(); got != want {
		r.Fatalf("MayBeLoaded = %v, want %v", got, want)
	}
}

// silenced calls test with a machine that went silent as it got the recipe, and
// last said that it rests: once after a brew that failed, and once after a
// Cancel during the load.
func silenced(t *testing.T, test func(r *rig)) {
	t.Helper()
	for name, trigger := range map[string]func(r *rig){
		"failed brew": func(r *rig) {
			r.brew("one").want(ErrNotAcknowledged)
			r.wantSent(0, 0, 1)
		},
		"cancel during the load": func(r *rig) {
			c := r.brew("one")
			r.clock.Advance(4 * time.Second)
			r.wantLoaded(true)
			r.cancel().want(ErrCancelUnconfirmed)
			c.want(ErrCancelled)
			r.wantSent(0, 0, 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			connected(t, func(r *rig) {
				r.wantLoaded(false)
				r.mute(true)
				trigger(r)
				r.wantState(protocol.AutoSelector)
				r.wantLoaded(true)
				test(r)
			})
		})
	}
}

// refusesAll checks that nothing but Cancel is let through.
func (r *rig) refusesAll() {
	r.Helper()
	before := len(r.m.Frames())
	token := r.token("two")
	brew := func() error { return r.s.Brew(context.Background(), "two", token, true, "owner") }
	for range 2 { // the refusal does not use up the token
		c := r.begin(brew)
		c.want(ErrNotReady)
		if !strings.Contains(c.err.Error(), "may still be loaded") {
			r.Fatalf("message = %q", c.err)
		}
	}
	r.put("one", "two", "three").want(ErrNotReady)
	wantErr(r.T, r.s.Release(), ErrNotReady)
	r.wantReleased(false)
	if sent := r.codes(before); len(sent) != 0 {
		r.Fatalf("sent %#04x", sent)
	}
	r.wantLoaded(true)
}

func TestARecipeThatMayStillBeLoaded(t *testing.T) {
	silenced(t, func(r *rig) {
		r.refusesAll()
		r.clock.Advance(time.Hour) // time alone is no evidence
		r.refusesAll()

		r.cancel().want(ErrCancelUnconfirmed)
		r.refusesAll()

		r.mute(false)
		r.cancel().want(nil)
		r.wantLoaded(false)
		r.brew("two").want(nil)
		r.wantLoaded(false) // it brews: the activity tells
	})
}

func TestWhatTheMachineSaysAboutTheRecipe(t *testing.T) {
	for _, code := range []byte{0x41, 0x01} { // someone emptied it at the machine
		silenced(t, func(r *rig) {
			r.mute(false)
			r.setState(0x1F)
			r.wantLoaded(true)
			r.setState(0x0C) // it may go on once it has water
			r.wantLoaded(true)
			r.setState(code)
			r.wantLoaded(false)
			must(t, r.s.Release())
		})
	}
	silenced(t, func(r *rig) { // it brewed after all
		r.mute(false)
		r.setState(0x1E)
		r.setState(0x22)
		r.wantLoaded(true)
		r.setState(0x24)
		r.wantLoaded(false)
	})
	silenced(t, func(r *rig) { // a rest after Brewing has to hold
		r.mute(false)
		r.setState(0x22)
		r.setState(0x41)
		r.refusesAll()
		r.clock.Advance(20 * time.Second)
		r.setState(0x10)
		r.setState(0x41)
		r.clock.Advance(29 * time.Second)
		r.refusesAll()
		r.clock.Advance(2 * time.Second)
		r.wantLoaded(false)
	})
}

// Without water the machine keeps the recipe, and may go on.
func TestARefusedRecipeMayStillBeLoaded(t *testing.T) {
	connected(t, func(r *rig) {
		r.filter(func(b []byte) [][]byte {
			if stateOf(b) == 0x1F {
				return [][]byte{stateReport(0x0C)}
			}
			if stateOf(b) == 0x41 {
				return nil // the cancel does not clear the problem
			}
			return [][]byte{b}
		})
		r.brew("one").want(ErrRefused)
		r.wantState(protocol.Error)
		r.wantLoaded(true)
		wantErr(t, r.s.Release(), ErrNotReady)
		r.cancel().want(ErrCancelUnconfirmed)
		r.wantLoaded(true)
		r.filter(nil)
		r.setState(0x41)
		r.wantLoaded(false)
		r.brew("one").want(nil)
	})
}

func TestTheLinkIsLostWithARecipeLoaded(t *testing.T) {
	silenced(t, func(r *rig) { // switched off and on
		r.mute(false)
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		r.wantLoaded(true)
		wantErr(t, r.s.Release(), ErrNotReady)
		r.m.PowerOn()
		r.clock.Advance(2 * time.Minute)
		if r.o.Status().Link != link.Connected {
			t.Fatal("not connected again")
		}
		r.wantLoaded(false)
		r.brew("two").want(nil)
	})
	silenced(t, func(r *rig) { // still armed on the new connection
		r.mute(false)
		r.setState(0x1F)
		r.m.DropLink()
		r.clock.Advance(time.Minute)
		r.wantState(protocol.Armed)
		r.wantLoaded(true)
		r.cancel().want(nil)
		r.wantLoaded(false)
	})
	// A state only read from the answer to the handshake is not a report.
	silenced(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.Mute, b.NoStateReport = false, true })
		r.m.SetState(0x41)
		r.m.DropLink()
		r.clock.Advance(time.Minute)
		if st := r.o.Status(); st.Link != link.Connected || !st.StateInferred {
			t.Fatalf("status = %+v", st)
		}
		r.refusesAll()
		r.cancel().want(nil)
		r.wantLoaded(false)
	})
	// Lost before the end of the load, by the brew itself.
	connected(t, func(r *rig) {
		r.m.DropAfter(5)
		r.brew("one").want(ErrLinkLost)
		r.wantLoaded(true)
	})
}

// The note goes with the next Send, and the status changes with the old state.
func TestAnOldStateIsNoEvidence(t *testing.T) {
	silenced(t, func(r *rig) {
		r.mute(false)
		r.filter(lose(0x41, 0x01))
		r.m.Weigh(10, 10)
		r.clock.Advance(time.Minute)
		r.refusesAll()
	})
}

// A resting state during the cancel does not stand in for its acknowledgement.
func TestCancelNeedsTheAcknowledgement(t *testing.T) {
	noAck := func(b []byte) [][]byte {
		if f, err := protocol.Decode(b); err == nil && f.Cmd == cmdCancel {
			return [][]byte{stateReport(0x41)}
		}
		if stateOf(b) == 0x41 {
			return nil
		}
		return [][]byte{b}
	}
	stray(t, 0x41, func(r *rig) {
		r.filter(noAck)
		r.cancel().want(ErrCancelUnconfirmed)
		r.wantOutcome(Running)
	})
	silenced(t, func(r *rig) {
		r.mute(false)
		r.filter(noAck)
		r.cancel().want(ErrCancelUnconfirmed)
		r.refusesAll()
	})
}

// A call that waits for the machine's state sends nothing, so what the machine
// reports meanwhile counts.
func TestAReportWhileAnotherCallWaits(t *testing.T) {
	silenced(t, func(r *rig) {
		r.mute(false)
		o, err := r.s.begin(KindDial)
		must(t, err)
		r.setState(0x1F)
		r.setState(0x41)
		r.s.end(o)
		r.wantLoaded(false)
	})
	for name, call := range map[string]func(r *rig) *call{
		"brew": func(r *rig) *call { return r.brew("two") },
		"dial": func(r *rig) *call { return r.put("one", "two", "three") },
	} {
		t.Run(name, func(t *testing.T) {
			for range 10 {
				connected(t, func(r *rig) {
					r.mute(true)
					r.brew("one").want(ErrNotAcknowledged)
					r.mute(false)
					r.silentAboutItsState()
					c := call(r)
					if !c.running() {
						t.Fatalf("refused at once: %v", c.err)
					}
					r.wantLoaded(true)
					r.setState(0x41)
					if err := c.wait(); err != nil {
						wantErr(t, err, ErrNotReady)
					}
					r.wantLoaded(false)
				})
			}
		})
	}
}

func TestAHoldThatEndsDuringACancel(t *testing.T) {
	silenced(t, func(r *rig) {
		r.mute(false)
		r.setState(0x22)
		r.setState(0x41)
		r.clock.Advance(28 * time.Second)
		r.mute(true)
		c := r.cancel()
		r.clock.Advance(4 * time.Second)
		r.wantLoaded(true)
		c.want(ErrCancelUnconfirmed)
		r.clock.Advance(2 * time.Second)
		r.wantLoaded(false)
	})
}

// The acknowledgement, a rest and Armed can come in one burst.
func TestArmedRightAfterTheCancel(t *testing.T) {
	for _, always := range []bool{false, true} {
		silenced(t, func(r *rig) {
			r.mute(false)
			_, _, before := r.sent()
			burst := true
			r.filter(func(b []byte) [][]byte {
				if f, err := protocol.Decode(b); err == nil && f.Cmd == cmdCancel && burst {
					burst = always
					return [][]byte{b, stateReport(0x41), stateReport(0x1F)}
				}
				if always && stateOf(b) == 0x41 {
					return nil
				}
				return [][]byte{b}
			})
			// The rest that the fake itself reports follows on the first burst.
			r.m.SetState(0x1F)
			c := r.cancel()
			if always {
				c.want(ErrCancelUnconfirmed)
				r.wantState(protocol.Armed)
				r.wantLoaded(true)
			} else {
				c.want(nil)
				r.wantState(protocol.AutoSelector)
				r.wantLoaded(false)
			}
			if _, _, now := r.sent(); now-before > 2 {
				t.Fatalf("%d cancels", now-before)
			}
		})
	}
	// The same without a Cancel.
	silenced(t, func(r *rig) {
		r.mute(false)
		r.filter(func(b []byte) [][]byte {
			if stateOf(b) == 0x41 {
				return [][]byte{b, stateReport(0x1F)}
			}
			return [][]byte{b}
		})
		r.m.SetState(0x01)
		r.setState(0x41)
		r.wantState(protocol.Armed)
		wantErr(t, r.s.Release(), ErrNotReady)
	})
}

func TestReleaseWithARecipeOnTheMachine(t *testing.T) {
	refused := func(r *rig) {
		r.Helper()
		err := r.s.Release()
		wantErr(r.T, err, ErrNotReady)
		if !strings.Contains(err.Error(), "ancel") {
			r.Fatalf("message = %q", err)
		}
		r.wantReleased(false)
	}
	connected(t, func(r *rig) {
		r.setState(0x1F)
		refused(r)
		r.boot() // the flag is forgotten, the state is not
		r.connect()
		r.wantState(protocol.Armed)
		r.wantLoaded(false)
		refused(r)
		r.cancel().want(nil)
		must(t, r.s.Release())
	})
	// Loading shows only once a recipe was sent on the connection.
	connected(t, func(r *rig) {
		r.setState(0x1D)
		must(t, r.s.Release())
	})
	connected(t, func(r *rig) {
		r.brew("one").want(nil)
		r.setState(0x24)
		r.setState(0x1D)
		r.wantState(protocol.Loading)
		refused(r)
		r.setState(0x41)
		must(t, r.s.Release())
	})
}

// No sentence speaks of one dial where all three are meant.
func TestTheMachineHasThreeDials(t *testing.T) {
	for _, err := range []error{ErrPresetsNotSaved, ErrModeNotRestored, ErrStateLost, errDialUntouched, errStillLoading, errByHand,
		dialCancelled(ErrCancelled), atRest(link.Status{Link: link.Connected, Machine: protocol.Event{State: protocol.SavingPresets}})} {
		if s := err.Error(); strings.Contains(s, "the dial ") || strings.Contains(s, "the dial.") || !strings.Contains(s, "dials") {
			t.Errorf("%q", s)
		}
	}
}
