package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func TestBrew(t *testing.T) {
	for name, starts := range map[string]int{"commit starts it": 0, "start needed": 1} {
		t.Run(name, func(t *testing.T) {
			connected(t, func(r *rig) {
				r.set(func(b *fakemachine.Behavior) { b.CommitWaits = starts == 1 })
				r.brew("one").want(nil)
				r.wantSent(1, starts, 0)
				if r.m.Starts() != 1 || count(r.codes(0), cmdMode) != 0 {
					t.Fatalf("starts = %d, sent %#04x", r.m.Starts(), r.codes(0))
				}
				a := r.wantOutcome(Running)
				if a.Kind != KindBrew || a.RecipeID != "one" || a.RecipeName != "one" || a.Author != "owner" || a.Started.IsZero() {
					t.Fatalf("activity = %+v", a)
				}
				r.setState(0x10)
				r.wantOutcome(Running)
				r.setState(0x24)
				r.wantOutcome(Done)
			})
		})
	}
}

func TestBrewFromProMode(t *testing.T) {
	service(t, func(r *rig) {
		r.m.PowerOff()
		r.m = fakemachine.New(r.clock, t.Errorf) // in Pro mode
		r.tr = &transport{Machine: r.m}
		r.boot()
		r.connect()
		r.wantState(protocol.Idle)
		r.brew("one").want(nil)
		r.wantSent(1, 0, 0)
	})
}

func TestBrewRefusals(t *testing.T) {
	ctx := context.Background()
	connected(t, func(r *rig) {
		token := r.token("one")
		wantErr(t, r.s.Brew(ctx, "one", token, false, "owner"), ErrNotConfirmed)
		wantErr(t, r.s.Brew(ctx, "one", "", true, "owner"), ErrBadToken)
		wantErr(t, r.s.Brew(ctx, "one", "nonsense", true, "owner"), ErrBadToken)
		// Not confirming did not use the token up; another recipe does.
		wantErr(t, r.s.Brew(ctx, "two", token, true, "owner"), ErrBadToken)
		wantErr(t, r.s.Brew(ctx, "one", token, true, "owner"), ErrBadToken)

		token = r.token("one")
		r.clock.Advance(2 * time.Minute)
		wantErr(t, r.s.Brew(ctx, "one", token, true, "owner"), ErrBadToken)

		for _, id := range []string{"missing", "../one", ""} {
			_, err := r.s.BrewToken(id)
			wantErr(t, err, ErrNoRecipe)
		}
		r.wantSent(0, 0, 0)
		if n := count(r.codes(0), cmdRecipe); n != 0 {
			t.Fatalf("%d recipes sent", n)
		}
		if _, ok := r.s.Activity(); ok {
			t.Fatal("a refusal is not an activity")
		}

		token = r.token("one")
		r.clock.Advance(2*time.Minute - time.Second)
		c := r.begin(func() error { return r.s.Brew(ctx, "one", token, true, "owner") })
		c.want(nil)
		wantErr(t, r.s.Brew(ctx, "one", token, true, "owner"), ErrBadToken)
		r.wantSent(1, 0, 0)
	})
}

func TestTokensAreBounded(t *testing.T) {
	connected(t, func(r *rig) {
		first := r.token("one")
		for range 1000 {
			r.token("two")
		}
		if n := len(r.s.tokens); n > maxTokens {
			t.Fatalf("%d tokens kept", n)
		}
		wantErr(t, r.s.Brew(context.Background(), "one", first, true, "owner"), ErrBadToken)
	})
}

func TestDoubleBrewOneStart(t *testing.T) {
	for _, waits := range []bool{false, true} {
		connected(t, func(r *rig) {
			r.set(func(b *fakemachine.Behavior) { b.CommitWaits = waits })
			token := r.token("one")
			brew := func() error { return r.s.Brew(context.Background(), "one", token, true, "owner") }
			a, b := r.begin(brew), r.begin(brew)
			first, second := a.wait(), b.wait()
			if first != nil {
				first, second = second, first
			}
			wantErr(t, first, nil)
			wantErr(t, second, ErrBadToken)
			if r.m.Starts() != 1 {
				t.Fatalf("%d starts", r.m.Starts())
			}
		})
	}
}

func TestPageAndAgentAtOnce(t *testing.T) {
	connected(t, func(r *rig) {
		page, agent := r.token("one"), r.token("two")
		var calls []*call
		gate := make(chan struct{})
		for _, f := range []func() error{
			func() error { <-gate; return r.s.Brew(context.Background(), "one", page, true, "owner") },
			func() error { <-gate; return r.s.Brew(context.Background(), "two", agent, true, "agent:x") },
		} {
			calls = append(calls, r.begin(f))
		}
		close(gate)
		first, second := calls[0].wait(), calls[1].wait()
		if first != nil {
			first, second = second, first
		}
		wantErr(t, first, nil)
		wantErr(t, second, ErrBusy)
		r.wantSent(1, 0, 0)
		if r.m.Starts() != 1 || count(r.codes(0), cmdRecipe) != 1 {
			t.Fatalf("starts = %d, sent %#04x", r.m.Starts(), r.codes(0))
		}
		// The refused one used up its token.
		wantErr(t, r.s.Brew(context.Background(), "one", page, true, "owner"), ErrBadToken)
		wantErr(t, r.s.Brew(context.Background(), "two", agent, true, "owner"), ErrBadToken)
	})
}

func TestBrewOnlyFromRest(t *testing.T) {
	for code, says := range map[byte]string{
		0x1F: "cancel it first", 0x24: "Lift the cup", 0x0C: "water", 0x0F: "beans",
		0x10: "brewing", 0x1E: "brew", 0x1D: "loaded", 0x43: "saving", 0x77: "not",
	} {
		t.Run(fmt.Sprintf("%#02x", code), func(t *testing.T) {
			connected(t, func(r *rig) {
				before := len(r.m.Frames())
				r.setState(code)
				// Something was loaded before, so that Loading is shown.
				if code == 0x1D {
					r.setState(0x41)
					r.brew("one").want(nil)
					r.setState(0x24)
					r.setState(code)
					before = len(r.m.Frames())
				}
				c := r.brew("one")
				c.want(ErrNotReady)
				if !strings.Contains(c.err.Error(), says) {
					t.Fatalf("message = %q, want %q in it", c.err, says)
				}
				if sent := r.codes(before); len(sent) != 0 {
					t.Fatalf("sent %#04x", sent)
				}
			})
		})
	}
}

func TestBrewWaitsForTheStateToBeKnown(t *testing.T) {
	service(t, func(r *rig) {
		r.silentAboutItsState()
		c := r.brew("one")
		r.clock.Advance(time.Second)
		if !c.running() {
			t.Fatalf("refused at once: %v", c.err)
		}
		r.setState(0x41)
		c.want(nil)
	})
	service(t, func(r *rig) {
		r.silentAboutItsState()
		before := len(r.m.Frames())
		r.brew("one").want(ErrNotReady)
		if sent := r.codes(before); len(sent) != 0 {
			t.Fatalf("sent %#04x", sent)
		}
	})
}

func TestReconnectingToAnArmedMachine(t *testing.T) {
	connected(t, func(r *rig) {
		r.setState(0x1F)
		r.m.DropLink()
		r.clock.Advance(5 * time.Second)
		if st := r.o.Status(); st.Link != link.Connected || !st.StateInferred || st.Machine.State != protocol.Armed {
			t.Fatalf("status = %+v", st)
		}
		r.brew("one").want(ErrNotReady)
		r.clock.Advance(time.Minute)
		r.wantSent(0, 0, 0)
		r.cancel().want(nil)
		r.brew("one").want(nil)
		r.wantSent(1, 0, 1)
	})
}

func TestBrewWithNoMachine(t *testing.T) {
	service(t, func(r *rig) {
		r.brew("one").want(ErrMachineOff)
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		r.brew("one").want(ErrMachineOff)
		r.m.PowerOn()
		r.clock.Advance(5 * time.Minute)
		if n := count(r.codes(0), cmdRecipe); n != 0 {
			t.Fatalf("%d recipes sent", n)
		}
		r.wantSent(0, 0, 0)
	})
}

func TestAgentStartOff(t *testing.T) {
	connected(t, func(r *rig) {
		off := Settings{AgentStartEnabled: false, ReleaseHours: 2}
		// Switched off between the token and the brew.
		for _, author := range []string{"agent:claude", "", "Owner", "owner ", "agent", "agent:owner", "page"} {
			must(t, r.s.SetSettings(Settings{AgentStartEnabled: true, ReleaseHours: 2}))
			token := r.token("one")
			must(t, r.s.SetSettings(off))
			wantErr(t, r.s.Brew(context.Background(), "one", token, true, author), ErrAgentStartOff)
			wantErr(t, r.s.Brew(context.Background(), "one", token, true, "owner"), ErrBadToken)
		}
		if n := count(r.codes(0), cmdRecipe); n != 0 {
			t.Fatalf("%d recipes sent", n)
		}
		r.brew("one").want(nil)
	})
}

func TestAgentSwitchedOffDuringTheLoad(t *testing.T) {
	connected(t, func(r *rig) {
		token := r.token("one")
		c := r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "agent:x") })
		r.clock.Advance(2 * time.Second)
		must(t, r.s.SetSettings(Settings{}))
		c.want(ErrAgentStartOff)
		r.wantSent(0, 0, 1)
		r.wantState(protocol.AutoSelector)
	})
}

func TestRecipeEditedAfterTheToken(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		token := r.token("one")
		e, err := r.lib.Get("one")
		must(t, err)
		e.Recipe.Pours[0].TempC = 95
		_, err = r.lib.Save(e.Recipe, "agent:x")
		must(t, err)
		wantErr(t, r.s.Brew(context.Background(), "one", token, true, "owner"), ErrRecipeChanged)
		wantErr(t, r.s.Brew(context.Background(), "one", token, true, "owner"), ErrBadToken)

		token = r.token("two")
		must(t, r.lib.Delete("two", "owner"))
		wantErr(t, r.s.Brew(context.Background(), "two", token, true, "owner"), ErrRecipeChanged)
		if n := count(r.codes(0), cmdRecipe); n != 0 {
			t.Fatalf("%d recipes sent", n)
		}
	})
}

func TestNoWaterNoBeans(t *testing.T) {
	for word, change := range map[string]func(*fakemachine.Behavior){
		"water": func(b *fakemachine.Behavior) { b.NoWater, b.CommitWaits = true, true },
		"beans": func(b *fakemachine.Behavior) { b.NoBeans = true },
	} {
		t.Run(word, func(t *testing.T) {
			connected(t, func(r *rig) {
				r.set(change)
				c := r.brew("one")
				c.want(ErrRefused)
				if !strings.Contains(c.err.Error(), word) || strings.Contains(c.err.Error(), "confirm") {
					t.Fatalf("message = %q", c.err)
				}
				r.wantSent(1, 0, 1)
				r.wantOutcome(Refused)
			})
		})
	}
}

func TestCommitSwallowed(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.SwallowCommit = true })
		r.brew("one").want(ErrNotAcknowledged)
		r.wantSent(1, 0, 1)
		r.wantState(protocol.AutoSelector)
		r.wantOutcome(Unknown)
	})
}

func TestStartNotAcknowledged(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.SwallowStart, b.CommitWaits = true, true })
		r.brew("one").want(ErrNotAcknowledged)
		r.wantSent(1, 1, 1)
		r.wantState(protocol.AutoSelector)
		if r.m.Starts() != 0 {
			t.Fatal("it brewed")
		}
	})
}

// A machine that says nothing at all after the load frames.
func TestSilentMachine(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.Mute = true })
		c := r.brew("one")
		c.want(ErrNotAcknowledged)
		if !strings.Contains(c.err.Error(), "did not confirm the cancel") {
			t.Fatalf("message = %q", c.err)
		}
		r.wantSent(0, 0, 1)
	})
	// Silent from commit on.
	connected(t, func(r *rig) {
		r.tr.write = func(b []byte) {
			if f, _ := protocol.Decode(b); f.Cmd == cmdCommit {
				r.set(func(b *fakemachine.Behavior) { b.Mute = true })
			}
		}
		c := r.brew("one")
		c.want(ErrNotAcknowledged)
		if !strings.Contains(c.err.Error(), "did not confirm the cancel") {
			t.Fatalf("message = %q", c.err)
		}
		r.wantSent(1, 0, 1)
	})
}

// Start leaves only on AwaitingConfirm, seen last and after commit.
func TestNoStartWithoutAwaitingConfirm(t *testing.T) {
	filters := map[string]func([]byte) [][]byte{
		"brewing before awaiting confirm":   swap(0x1E),
		"awaiting confirm lost":             lose(0x1E),
		"awaiting confirm and brewing lost": lose(0x1E, 0x22),
	}
	for name, filter := range filters {
		t.Run(name, func(t *testing.T) {
			service(t, func(r *rig) {
				r.filter(filter)
				r.connect()
				err := r.brew("one").wait()
				if name == "awaiting confirm and brewing lost" {
					wantErr(t, err, ErrNotAcknowledged)
					r.wantSent(1, 0, 1)
				} else {
					wantErr(t, err, nil)
					r.wantSent(1, 0, 0)
				}
			})
		})
	}
	t.Run("silence with a machine that waits", func(t *testing.T) {
		service(t, func(r *rig) {
			r.filter(lose(0x1E))
			r.set(commitWaits)
			r.connect()
			r.brew("one").want(ErrNotAcknowledged)
			r.wantSent(1, 0, 1)
		})
	})
	// Any state but AwaitingConfirm after it, also when the two were swapped.
	for _, code := range []byte{0x41, 0x01, 0x24, 0x1F, 0x0C, 0x77} {
		for _, swapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%#02x swapped=%v", code, swapped), func(t *testing.T) {
				service(t, func(r *rig) {
					if swapped {
						r.filter(swap(0x1E))
					}
					r.set(commitWaits)
					r.connect()
					c := r.brew("one")
					r.clock.Advance(3400 * time.Millisecond)
					if count(r.codes(0), cmdCommit) != 1 {
						t.Fatal("not committed yet")
					}
					r.setState(code)
					if err := c.wait(); err == nil {
						t.Fatal("no error")
					}
					r.wantSent(1, 0, 1)
				})
			})
		}
	}
}

// Someone uses the machine's own buttons between Armed and commit, or during
// the load. The machine's state decides, and nothing is pressed for them.
func TestSomeoneAtTheMachineDuringTheLoad(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(commitWaits)
		c := r.brew("one")
		r.clock.Advance(5 * time.Second) // committed, waiting
		r.setState(0x22)                 // confirmed at the machine
		c.want(nil)
		r.wantSent(1, 0, 0)
	})
}

// Someone brews at the machine while ours still has its first frames to send.
// Theirs goes on: it gets no recipe and no cancel.
func TestABrewBegunAtTheMachineBeforeTheRecipe(t *testing.T) {
	const cmdDose, cmdCup = 0x1FA6, 0x1FA8
	for _, state := range []byte{0x1E, 0x22, 0x10, 0x3B} {
		t.Run(fmt.Sprintf("%#02x", state), func(t *testing.T) {
			connected(t, func(r *rig) {
				token := r.token("one")
				brew := func() error { return r.s.Brew(context.Background(), "one", token, true, "owner") }
				c := r.begin(brew)
				r.clock.Advance(time.Second)
				sent := len(r.m.Frames())
				r.setState(state)
				c.want(ErrStartedAtMachine)
				r.clock.Advance(time.Minute)
				if got := r.codes(sent); !slices.Equal(got, []uint16{cmdDose, cmdCup}) {
					t.Fatalf("sent %#04x into a brew", got)
				}
				if a := r.wantOutcome(Refused); a.Detail != ErrStartedAtMachine.Message {
					t.Errorf("detail = %q", a.Detail)
				}
				r.wantLoaded(false)
				r.begin(brew).want(ErrBadToken)
				r.setState(0x41) // theirs is over
				r.brew("one").want(nil)
			})
		})
	}
	// The service is stopped, or the brew is cancelled, in that same moment.
	connected(t, func(r *rig) {
		c := r.brew("one")
		r.clock.Advance(time.Second)
		r.setState(0x22)
		r.stop()
		r.stop = func() {}
		c.want(ErrStartedAtMachine)
		r.wantSent(0, 0, 0)
	})
	connected(t, func(r *rig) {
		c := r.brew("one")
		r.clock.Advance(time.Second)
		r.setState(0x22)
		r.cancel().want(nil) // whoever asks for it means what pours
		c.want(ErrCancelled)
		r.wantSent(0, 0, 1)
	})
}

// Something happens right after Armed, before commit can leave: commit does not.
func TestNoCommitAfterArmedHasPassed(t *testing.T) {
	for code, want := range map[byte]error{
		0x22: nil, // confirmed at the machine
		0x1E: ErrNotAcknowledged, 0x41: ErrNotAcknowledged, 0x01: ErrNotAcknowledged, 0x24: ErrNotAcknowledged, 0x0C: ErrRefused, 0x77: ErrNotAcknowledged,
	} {
		t.Run(fmt.Sprintf("%#02x", code), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.filter(func(b []byte) [][]byte {
					if stateOf(b) == 0x1F {
						b = append(b[:len(b):len(b)], stateReport(code)...)
					}
					return [][]byte{b}
				})
				r.brew("one").want(want)
				cancels := 1
				if want == nil {
					cancels = 0
				}
				r.wantSent(0, 0, cancels)
			})
		})
	}
	connected(t, func(r *rig) { // refused while loading
		r.filter(func(b []byte) [][]byte {
			if stateOf(b) == 0x1F {
				b = stateReport(0x0F)
			}
			return [][]byte{b}
		})
		r.brew("one").want(ErrRefused)
		r.wantSent(0, 0, 1)
		r.wantOutcome(Refused)
	})
}

func TestAnUnusableRecipe(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		dir := t.TempDir()
		bad := testRecipe("Too hot")
		bad.Pours[0].TempC = 120
		must(t, os.WriteFile(filepath.Join(dir, "hot.yaml"), bad.YAML(), 0o600))
		must(t, os.WriteFile(filepath.Join(dir, "torn.yaml"), []byte("name: [x"), 0o600))
		lib, err := library.Open(dir)
		must(t, err)
		r.s.lib = lib
		for _, id := range []string{"hot", "torn"} {
			_, err := r.s.BrewToken(id)
			wantErr(t, err, ErrNoRecipe)
			t.Log(err)
			r.put(id, id, id).want(ErrNoRecipe)
		}
	})
}

func TestWeakLoadIsNeverCommitted(t *testing.T) {
	service(t, func(r *rig) {
		r.filter(lose(0x1F))
		r.connect()
		r.brew("one").want(ErrNotAcknowledged)
		r.wantSent(0, 0, 1)
		r.wantOutcome(Refused)
	})
}

func TestWriteFails(t *testing.T) {
	for _, cmd := range []uint16{cmdRecipe, cmdCommit, cmdStart} {
		t.Run(fmt.Sprintf("%#04x", cmd), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.set(commitWaits)
				r.tr.write = func(b []byte) {
					if f, _ := protocol.Decode(b); f.Cmd == cmd {
						r.m.FailNextWrite()
					}
				}
				r.brew("one").want(ErrNotAcknowledged)
				all := r.codes(0)
				if count(all, cmd) != 0 || count(all, cmdCancel) != 1 || count(all, cmdStart) != 0 || r.m.Starts() != 0 {
					t.Fatalf("sent %#04x", all)
				}
				r.wantState(protocol.AutoSelector)
			})
		})
	}
}

// The link drops as the nth frame of a brew arrives. Whatever the machine did
// with it, nothing more is sent once the link is back.
func TestDropBeforeStartNeverStartsLater(t *testing.T) {
	for _, waits := range []bool{false, true} {
		frames := 6
		if waits {
			frames = 7
		}
		for n := 1; n <= frames; n++ {
			t.Run(fmt.Sprintf("waits=%v frame %d", waits, n), func(t *testing.T) {
				connected(t, func(r *rig) {
					r.set(func(b *fakemachine.Behavior) { b.CommitWaits = waits })
					before := len(r.m.Frames())
					r.m.DropAfter(n)
					c := r.brew("one")
					want := ErrLinkLost
					if n >= 6 {
						want = ErrMayBeBrewing
					}
					c.want(want)
					r.wantOutcome(LinkLost)
					r.clock.Advance(3 * time.Minute)
					if r.o.Status().Link != link.Connected {
						t.Fatal("not connected again")
					}
					for _, cmd := range r.codes(before + n) {
						if cmd != 0x1FA4 && cmd != 0x1F56 {
							t.Fatalf("sent %#04x after the drop", cmd)
						}
					}
				})
			})
		}
	}
}

// The link drops only as the cancel that follows a silent commit arrives.
func TestDropDuringTheCleanup(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.SwallowCommit = true })
		r.m.DropAfter(7)
		r.brew("one").want(ErrMayBeBrewing)
		r.wantOutcome(LinkLost)
		r.clock.Advance(3 * time.Minute)
		r.wantSent(1, 0, 1)
	})
}

// The caller goes away at every moment of a brew.
func TestCallerGoesAway(t *testing.T) {
	for _, waits := range []bool{false, true} {
		for at := time.Duration(0); at <= 14*time.Second; at += 400 * time.Millisecond {
			connected(t, func(r *rig) {
				r.set(func(b *fakemachine.Behavior) { b.CommitWaits = waits })
				ctx, cancel := context.WithCancel(context.Background())
				token := r.token("one")
				c := r.begin(func() error { return r.s.Brew(ctx, "one", token, true, "owner") })
				r.clock.Advance(at)
				cancel()
				c.want(nil)
				if r.m.Starts() != 1 {
					t.Fatalf("left at %v: %d starts", at, r.m.Starts())
				}
			})
		}
	}
	connected(t, func(r *rig) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		token := r.token("one")
		before := len(r.m.Frames())
		if err := r.s.Brew(ctx, "one", token, true, "owner"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if sent := r.codes(before); len(sent) != 0 {
			t.Fatalf("sent %#04x", sent)
		}
	})
	service(t, func(r *rig) { // while it waits for the state
		r.silentAboutItsState()
		before := len(r.m.Frames())
		ctx, cancel := context.WithCancel(context.Background())
		token := r.token("one")
		c := r.begin(func() error { return r.s.Brew(ctx, "one", token, true, "owner") })
		cancel()
		synctest.Wait()
		if c.running() || !errors.Is(c.err, context.Canceled) || len(r.codes(before)) != 0 {
			t.Fatalf("err = %v, sent %#04x", c.err, r.codes(before))
		}
	})
}

// Cancel at every moment of a brew: nothing that can pour follows it.
func TestCancelAtEveryStage(t *testing.T) {
	for _, waits := range []bool{false, true} {
		for at := time.Duration(0); at <= 14*time.Second; at += 100 * time.Millisecond {
			connected(t, func(r *rig) {
				r.set(func(b *fakemachine.Behavior) { b.CommitWaits = waits })
				c := r.brew("one")
				r.clock.Advance(at)
				running := c.running()
				r.cancel().want(nil)
				err := c.wait()
				if running {
					wantErr(t, err, ErrCancelled)
				} else {
					wantErr(t, err, nil)
				}
				r.clock.Advance(time.Minute)
				all := r.codes(0)
				first := 0
				for all[first] != cmdCancel {
					first++
				}
				if after := all[first:]; count(after, cmdCommit)+count(after, cmdStart)+count(after, cmdRecipe) != 0 {
					t.Fatalf("cancelled at %v: sent %#04x", at, all)
				}
				r.wantState(protocol.AutoSelector)
				r.wantOutcome(Cancelled)
			})
		}
	}
}

// Cancel arrives while the commit or start frame is being written.
func TestCancelDuringTheWrite(t *testing.T) {
	for _, cmd := range []uint16{cmdRecipe, cmdCommit, cmdStart} {
		t.Run(fmt.Sprintf("%#04x", cmd), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.set(commitWaits)
				hold, held := make(chan struct{}), make(chan struct{})
				r.tr.write = func(b []byte) {
					if f, _ := protocol.Decode(b); f.Cmd == cmd {
						close(held)
						<-hold
					}
				}
				c := r.brew("one")
				r.until(held, time.Minute)
				stop := r.cancel()
				close(hold)
				stop.want(nil)
				c.want(ErrCancelled)
				all := r.codes(0)
				if all[len(all)-1] != cmdCancel || r.m.Starts() != 0 {
					t.Fatalf("sent %#04x", all)
				}
				r.wantState(protocol.AutoSelector)
			})
		})
	}
}

func TestCancelOutsideABrew(t *testing.T) {
	connected(t, func(r *rig) {
		r.cancel().want(nil) // at rest
		for _, code := range []byte{0x22, 0x10, 0x1E, 0x1F} {
			r.setState(code) // by someone at the machine
			r.cancel().want(nil)
			r.wantState(protocol.AutoSelector)
		}
		r.wantSent(0, 0, 5)
	})
	service(t, func(r *rig) {
		r.cancel().want(ErrMachineOff)
	})
	connected(t, func(r *rig) {
		r.setState(0x10)
		r.set(func(b *fakemachine.Behavior) { b.Mute = true })
		r.cancel().want(ErrCancelUnconfirmed)
	})
	connected(t, func(r *rig) {
		r.setState(0x10)
		r.m.DropAfter(1)
		r.cancel().want(ErrCancelUnconfirmed)
	})
	connected(t, func(r *rig) { // the caller has gone already
		r.setState(0x10)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r.begin(func() error { return r.s.Cancel(ctx) }).want(nil)
		r.wantState(protocol.AutoSelector)
	})
}

// A real machine takes a moment to arm. A cancel that comes before that is
// acknowledged, and the machine arms after it.
func TestCancelOvertakenByArming(t *testing.T) {
	service(t, func(r *rig) {
		var armedLate atomic.Bool
		r.filter(func(b []byte) [][]byte {
			if armedLate.Load() && stateOf(b) == 0x1F {
				return nil // held back: the machine is not armed yet
			}
			if f, err := protocol.Decode(b); err == nil && f.Cmd == cmdCancel {
				// A last word from before the recipe, just ahead of the answer.
				return [][]byte{stateReport(0x41), b}
			}
			return [][]byte{b}
		})
		r.connect()
		armedLate.Store(true)
		c := r.brew("one")
		r.clock.Advance(3400 * time.Millisecond)
		// The recipe is out and Armed has not come. The machine rests until now.
		r.setState(0x41)
		armedLate.Store(false)
		stop := r.cancel()
		c.want(ErrCancelled)
		r.setState(0x1F)
		stop.want(nil)
		r.wantState(protocol.AutoSelector)
		r.wantSent(0, 0, 2)
	})
}

func TestTheOutcomeIsFollowed(t *testing.T) {
	brewing := func(t *testing.T, test func(r *rig)) {
		t.Helper()
		connected(t, func(r *rig) {
			r.brew("one").want(nil)
			r.setState(0x10)
			test(r)
		})
	}
	brewing(t, func(r *rig) { // the end was missed
		r.clock.Advance(3 * time.Minute)
		r.setState(0x41)
		a := r.wantOutcome(Done)
		if a.Ended.Sub(a.Started) < 3*time.Minute {
			t.Fatalf("activity = %+v", a)
		}
		r.setState(0x01)
		r.wantOutcome(Done)
	})
	// Stopped at the machine: 125 s of pours and pauses come after about 20 s of
	// grinding.
	for _, after := range []time.Duration{20 * time.Second, 90 * time.Second, 120 * time.Second, 140 * time.Second} {
		connected(t, func(r *rig) {
			r.set(commitWaits) // so that loading and the commit wait take long
			r.brew("one").want(nil)
			r.clock.Advance(after)
			r.setState(0x41)
			if after+30*time.Second < 145*time.Second {
				r.wantOutcome(Running)
			}
			r.clock.Advance(31 * time.Second)
			if a := r.wantOutcome(Unknown); !strings.Contains(a.Detail, "did not confirm") {
				t.Fatalf("detail = %q", a.Detail)
			}
		})
	}
	brewing(t, func(r *rig) { // a cancel that failed, and a brew that went on
		r.set(func(b *fakemachine.Behavior) { b.Mute = true })
		r.cancel().want(ErrCancelUnconfirmed)
		r.set(func(b *fakemachine.Behavior) { b.Mute = false })
		r.clock.Advance(3 * time.Minute)
		r.setState(0x41)
		r.wantOutcome(Done)
	})
	brewing(t, func(r *rig) {
		r.m.DropLink()
		r.wantOutcome(LinkLost)
		r.clock.Advance(time.Minute)
		r.setState(0x24)
		r.wantOutcome(LinkLost)
		r.wantSent(1, 0, 0)
	})
	brewing(t, func(r *rig) { // nothing more is ever heard
		r.clock.Advance(time.Hour)
		r.wantOutcome(Unknown)
	})
	brewing(t, func(r *rig) {
		r.setState(0x0C)
		if a := r.wantOutcome(Refused); !strings.Contains(a.Detail, "water") {
			t.Fatalf("activity = %+v", a)
		}
	})
	brewing(t, func(r *rig) {
		r.cancel().want(nil)
		r.wantOutcome(Cancelled)
	})
	brewing(t, func(r *rig) { // the next brew has its own
		r.setState(0x24)
		r.setState(0x41)
		r.wantOutcome(Done)
		r.brew("two").want(nil)
		if a := r.wantOutcome(Running); a.RecipeID != "two" {
			t.Fatalf("activity = %+v", a)
		}
	})
	// The dial screen is not a finished brew.
	connected(t, func(r *rig) {
		r.setState(0x10)
		r.setState(0x24)
		r.setState(0x41)
		if a, ok := r.s.Activity(); ok {
			t.Fatalf("activity = %+v", a)
		}
	})
}

func TestCloseDuringABrew(t *testing.T) {
	for at := time.Duration(0); at <= 10*time.Second; at += 400 * time.Millisecond {
		connected(t, func(r *rig) {
			r.set(commitWaits)
			c := r.brew("one")
			r.clock.Advance(at)
			running := c.running()
			closed := r.begin(func() error { r.s.Close(); return nil })
			closed.want(nil)
			err := c.wait()
			if !running {
				t.Fatalf("over after %v", at)
			}
			wantErr(t, err, ErrClosed)
			all := r.codes(0)
			if all[len(all)-1] != cmdCancel || count(all, cmdCancel) != 1 || r.m.Starts() != 0 {
				t.Fatalf("closed at %v: sent %#04x", at, all)
			}
			wantErr(t, r.s.Cancel(context.Background()), ErrClosed)
		})
	}
}

// The fake plays a whole brew by itself, weights and all.
func TestAWholeBrew(t *testing.T) {
	connected(t, func(r *rig) {
		ctx, cancel := context.WithCancel(context.Background())
		played := make(chan struct{})
		go func() { r.m.Run(ctx); close(played) }()
		r.brew("one").want(nil)
		r.clock.Advance(20 * time.Second)
		r.wantOutcome(Running)
		r.brew("two").want(ErrNotReady)
		r.clock.Advance(15 * time.Second)
		r.wantOutcome(Done)
		r.clock.Advance(time.Minute)
		r.brew("two").want(nil) // the cup was lifted
		if r.m.Starts() != 2 {
			t.Fatalf("%d starts", r.m.Starts())
		}
		cancel()
		<-played
	})
}

// Agents are switched off while the machine counts down.
func TestAgentSwitchedOffBeforeStart(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(commitWaits)
		token := r.token("one")
		c := r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "agent:x") })
		r.clock.Advance(6 * time.Second)
		r.wantSent(1, 0, 0)
		must(t, r.s.SetSettings(Settings{ReleaseHours: 2}))
		c.want(ErrAgentStartOff)
		r.wantSent(1, 0, 1)
		r.wantState(protocol.AutoSelector)
	})
}

// The recipe is read before the machine is looked at, so that no slow read lies
// between the look and the first frame.
func TestTheRecipeIsReadBeforeTheMachineIsLookedAt(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		token := r.token("one")
		must(t, r.lib.Delete("one", "owner"))
		r.setState(0x10)
		wantErr(t, r.s.Brew(context.Background(), "one", token, true, "owner"), ErrRecipeChanged)
	})
}

// The first cancel of a machine that may still arm fails; the next one must not
// believe that it rests either.
func TestASecondCancelDuringArming(t *testing.T) {
	service(t, func(r *rig) {
		r.connect()
		r.filter(lose(0x1D, 0x1F))
		c := r.brew("one")
		r.clock.Advance(3400 * time.Millisecond)
		r.set(func(b *fakemachine.Behavior) { b.Mute = true })
		r.cancel().want(ErrCancelUnconfirmed)
		c.want(ErrCancelled)
		r.set(func(b *fakemachine.Behavior) { b.Mute = false })
		r.filter(nil)

		second := r.cancel()
		r.clock.Advance(time.Second)
		if !second.running() {
			t.Fatalf("the second cancel returned %v at once", second.err)
		}
		r.setState(0x1F)
		second.want(nil)
		r.wantState(protocol.AutoSelector)
	})
}

// A machine that waits for beans may go on when it gets them.
func TestCancelWhileTheMachineReportsAProblem(t *testing.T) {
	connected(t, func(r *rig) {
		r.setState(0x0F)
		c := r.cancel()
		c.want(ErrCancelUnconfirmed)
		if !strings.Contains(c.err.Error(), "screen before") {
			t.Fatalf("message = %q", c.err)
		}
		r.wantSent(0, 0, 1)
	})
	connected(t, func(r *rig) {
		r.set(func(b *fakemachine.Behavior) { b.NoBeans = true })
		c := r.brew("one")
		c.want(ErrRefused)
		if !strings.Contains(c.err.Error(), "screen before") {
			t.Fatalf("message = %q", c.err)
		}
	})
}

// The Loading and the resting state that follow a session start come at any
// moment of a brew. Whatever that does to it, it brews once or not at all, and
// Brew says which.
func TestBrewWhileTheMachineShowsLoading(t *testing.T) {
	for _, waits := range []bool{false, true} {
		for _, second := range []bool{false, true} { // on this connection
			for rest := 2250 * time.Millisecond; rest < 15*time.Second; rest += 400 * time.Millisecond {
				connected(t, func(r *rig) {
					before := 0
					if second {
						r.brewedUnplayed()
						before = 1
					}
					r.set(func(b *fakemachine.Behavior) { b.CommitWaits = waits })
					r.echoes(rest-950*time.Millisecond, rest)
					err := r.brew("one").wait()
					all := r.codes(0)
					commits, starts, brews := count(all, cmdCommit)-before, count(all, cmdStart), r.m.Starts()-before
					if commits > 1 || starts > 1 || brews > 1 || (err == nil) != (brews == 1) {
						t.Errorf("waits %v, second %v, rest after %v: %d commits, %d starts, %d brews, %v", waits, second, rest, commits, starts, brews, err)
					}
					// Measured at up to 2.3 s. From 3.3 s on, when the recipe goes
					// out, the brew of a machine that waits for start is cancelled.
					if rest < 3300*time.Millisecond && err != nil {
						t.Errorf("lost: %v", err)
					}
				})
			}
		}
	}
}
