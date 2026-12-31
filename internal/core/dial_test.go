package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

func (r *rig) wantPresets(ids ...string) {
	r.Helper()
	r.wantStored(testRecipe(ids[0]), testRecipe(ids[1]), testRecipe(ids[2]))
}

func (r *rig) wantStored(a, b, c recipe.Recipe) {
	r.Helper()
	want, err := protocol.SavePresets(a, b, c)
	must(r.T, err)
	got := r.m.Presets()
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			r.Fatalf("preset %d = % x, want % x", i, got[i], want[i])
		}
	}
}

func (r *rig) wantDial(stale bool, ids ...string) Dial {
	r.Helper()
	d := r.s.Dial()
	if d.Stale != stale || d.Source != "pi-record" {
		r.Fatalf("dial = %+v, want stale %v", d, stale)
	}
	for i, s := range d.Slots {
		if s.RecipeID != ids[i] || s.Known != (ids[i] != "") || s.Known != (s.Snapshot != nil) || s.Known == s.WrittenAt.IsZero() {
			r.Fatalf("slot %v = %+v, want %q", Slot(i), s, ids[i])
		}
	}
	return d
}

func TestPutOnDial(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		r.wantDial(false, "", "", "")
		c := r.put("one", "two", "three")
		if a := r.wantOutcome(Running); a.Kind != KindDial || a.Slots != [3]string{"one", "two", "three"} {
			t.Fatalf("activity = %+v", a)
		}
		c.want(nil)
		r.wantOutcome(Done)
		r.wantPresets("one", "two", "three")
		d := r.wantDial(false, "one", "two", "three")
		for _, s := range d.Slots {
			if s.Library != LibrarySame {
				t.Fatalf("slot = %+v", s)
			}
		}
		if !r.m.Auto() {
			t.Fatal("left in Pro mode")
		}
		if n := count(r.codes(0), cmdPreset); n != 3 {
			t.Fatalf("%d presets sent", n)
		}
		// The documented gaps.
		var at []time.Time
		for _, f := range r.m.Frames() {
			if d, _ := protocol.Decode(f.Frame); d.Cmd == cmdPreset || d.Cmd == cmdMode {
				at = append(at, f.At)
			}
		}
		if at[1].Sub(at[0]) < protocol.PresetSettle || at[2].Sub(at[1]) < protocol.PresetGap || at[3].Sub(at[2]) < protocol.PresetGap {
			t.Fatalf("frames at %v", at)
		}
		r.wantSent(0, 0, 0)

		// The others keep what is recorded, though the library has moved on.
		r.wantPresets("one", "two", "three")
		e, err := r.lib.Get("one")
		must(t, err)
		e.Recipe.Grind = 30
		_, err = r.lib.Save(e.Recipe, "owner")
		must(t, err)
		must(t, r.lib.Delete("two", "owner"))
		d = r.wantDial(false, "one", "two", "three")
		if d.Slots[0].Library != LibraryEdited || d.Slots[1].Library != LibraryDeleted || d.Slots[2].Library != LibrarySame {
			t.Fatalf("dial = %+v", d)
		}
		r.put("", "", "four").want(nil)
		r.wantPresets("one", "two", "four")
		r.wantDial(false, "one", "two", "four")

		// It is a copy.
		d.Slots[0].Snapshot.Pours[0].TempC = 40
		if r.s.Dial().Slots[0].Snapshot.Pours[0].TempC == 40 {
			t.Fatal("the record can be changed from outside")
		}
		r.boot()
		r.wantDial(false, "one", "two", "four")
	})
}

func TestPutOnDialInProMode(t *testing.T) {
	service(t, func(r *rig) {
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.tr = &transport{Machine: r.m}
		r.boot()
		r.connect()
		r.put("one", "two", "three").want(nil)
		if r.m.Auto() {
			t.Fatal("left in Auto mode")
		}
		r.wantDial(false, "one", "two", "three")
	})
}

func TestPutOnDialNeedsThreeKnown(t *testing.T) {
	connected(t, func(r *rig) {
		before := len(r.m.Frames())
		c := r.put("", "one", "")
		c.wait()
		var unknown *SlotsUnknownError
		if !errors.As(c.err, &unknown) || !slices.Equal(unknown.Slots, []Slot{A, C}) || !strings.Contains(c.err.Error(), "A and C") {
			t.Fatalf("err = %v", c.err)
		}
		r.put("one", "missing", "two").want(ErrNoRecipe)
		if len(r.codes(before)) != 0 {
			t.Fatalf("sent %#04x", r.codes(before))
		}
		r.wantDial(false, "", "", "")
	})
}

func TestPutOnDialOnlyAtRest(t *testing.T) {
	for _, code := range []byte{0x1F, 0x10, 0x24, 0x0F, 0x1E, 0x43} {
		connected(t, func(r *rig) {
			r.setState(code)
			before := len(r.m.Frames())
			r.put("one", "two", "three").want(ErrNotReady)
			if len(r.codes(before)) != 0 {
				t.Fatalf("sent %#04x", r.codes(before))
			}
			r.wantDial(false, "", "", "")
		})
	}
	service(t, func(r *rig) {
		r.put("one", "two", "three").want(ErrMachineOff)
	})
}

func TestBrewAndDialExcludeEachOther(t *testing.T) {
	connected(t, func(r *rig) {
		c := r.put("one", "two", "three")
		for i := 0; c.running(); i++ {
			r.brew("one").want(ErrBusy)
			wantErr(t, r.s.Cancel(context.Background()), ErrBusy)
			wantErr(t, r.s.Release(), ErrBusy)
			wantErr(t, r.s.PutOnDial(context.Background(), [3]string{"one", "one", "one"}, "owner"), ErrBusy)
			r.clock.Advance(100 * time.Millisecond)
		}
		c.want(nil)
		r.wantSent(0, 0, 0)
	})
	connected(t, func(r *rig) {
		c := r.brew("one")
		r.put("one", "two", "three").want(ErrBusy)
		c.want(nil)
		r.put("one", "two", "three").want(ErrNotReady)
		if n := count(r.codes(0), cmdPreset); n != 0 {
			t.Fatalf("%d presets sent", n)
		}
	})
}

// The link drops as the nth frame of a preset write arrives.
func TestPresetWriteFailureMarksStale(t *testing.T) {
	for n := 1; n <= 6; n++ {
		t.Run(fmt.Sprint("frame ", n), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.put("one", "two", "three").want(nil)
				before := len(r.m.Frames())
				r.m.DropAfter(n)
				err := r.put("four", "", "").wait()
				switch {
				case n <= 2: // before any preset
					wantErr(t, err, ErrLinkLost)
					r.wantOutcome(LinkLost)
					r.wantDial(false, "one", "two", "three")
				case n <= 5:
					wantErr(t, err, ErrPresetsNotSaved)
					r.wantOutcome(LinkLost)
					r.wantDial(true, "one", "two", "three")
					r.boot()
					r.wantDial(true, "one", "two", "three")
				default: // saved, and only the mode is wrong
					wantErr(t, err, ErrModeNotRestored)
					r.wantOutcome(Done)
					r.wantDial(false, "four", "two", "three")
				}
				r.clock.Advance(3 * time.Minute)
				for _, cmd := range r.codes(before + n) {
					if cmd != 0x1FA4 && cmd != 0x1F56 {
						t.Fatalf("sent %#04x after the drop", cmd)
					}
				}
			})
		})
	}
}

func TestPresetsNotConfirmed(t *testing.T) {
	t.Run("lost", func(t *testing.T) {
		service(t, func(r *rig) {
			r.filter(lose(0x25))
			r.connect()
			r.put("one", "two", "three").want(ErrPresetsNotSaved)
			r.wantDial(true, "", "", "")
			if !r.m.Auto() {
				t.Fatal("the mode was not restored")
			}
		})
	})
	t.Run("swapped", func(t *testing.T) {
		service(t, func(r *rig) {
			r.filter(swap(0x25))
			r.connect()
			r.put("one", "two", "three").want(nil)
			r.wantDial(false, "one", "two", "three")
		})
	})
	t.Run("a preset is not written", func(t *testing.T) {
		connected(t, func(r *rig) {
			n := 0
			r.tr.write = func(b []byte) {
				if f, _ := protocol.Decode(b); f.Cmd == cmdPreset {
					if n++; n == 2 {
						r.m.FailNextWrite()
					}
				}
			}
			r.put("one", "two", "three").want(ErrPresetsNotSaved)
			r.wantDial(true, "", "", "")
			if !r.m.Auto() || count(r.codes(0), cmdPreset) != 1 {
				t.Fatalf("auto %v, sent %#04x", r.m.Auto(), r.codes(0))
			}
			// The machine hangs, so the next write is refused until it is reset.
			r.put("one", "two", "three").want(ErrNotReady)
		})
	})
	t.Run("someone switches to Auto", func(t *testing.T) {
		connected(t, func(r *rig) {
			c := r.put("one", "two", "three")
			r.clock.Advance(1200 * time.Millisecond)
			r.m.StartInAuto()
			c.want(ErrPresetsNotSaved)
			r.wantDial(true, "", "", "")
		})
	})
}

// A mode that could not be put back is put back by the next write.
func TestTheModeIsRememberedAcrossARestart(t *testing.T) {
	connected(t, func(r *rig) {
		r.m.DropAfter(3)
		r.put("one", "two", "three").want(ErrPresetsNotSaved)
		r.boot()
		r.m.PowerOff()
		r.m.PowerOn()
		r.clock.Advance(time.Minute)
		if r.m.Auto() || r.o.Status().Machine.State != protocol.Idle {
			t.Fatal("expected a machine resting in Pro mode")
		}
		r.put("one", "two", "three").want(nil)
		if !r.m.Auto() {
			t.Fatal("left in Pro mode")
		}
		r.wantDial(false, "one", "two", "three")
	})
}

// The power goes at any moment of a write: what is on the card then is read by
// the next start.
func TestPowerCutDuringPresetWrite(t *testing.T) {
	connected(t, func(r *rig) {
		r.put("one", "two", "three").want(nil)
		var onDisk [][]byte
		r.tr.write = func(b []byte) {
			if f, _ := protocol.Decode(b); f.Cmd == cmdPreset {
				data, err := os.ReadFile(r.path)
				must(t, err)
				onDisk = append(onDisk, data)
			}
		}
		r.put("four", "", "").want(nil)
		if len(onDisk) != 3 {
			t.Fatalf("%d presets", len(onDisk))
		}
		for _, data := range onDisk {
			path := t.TempDir() + "/state.json"
			must(t, os.WriteFile(path, data, 0o600))
			s, err := New(r.lib, link.NewOwner(r.tr, r.wall), path, r.wall)
			must(t, err)
			if d := s.Dial(); !d.Stale || !d.Slots[0].Known {
				t.Fatalf("dial = %+v", d)
			}
			s.Close()
		}
		r.wantDial(false, "four", "two", "three")
	})
}

func TestTheDialIsWrittenThoughTheCallerWent(t *testing.T) {
	for at := time.Duration(0); at < 4*time.Second; at += 200 * time.Millisecond {
		connected(t, func(r *rig) {
			ctx, cancel := context.WithCancel(context.Background())
			c := r.begin(func() error { return r.s.PutOnDial(ctx, [3]string{"one", "two", "three"}, "owner") })
			r.clock.Advance(at)
			cancel()
			c.want(nil)
			r.wantDial(false, "one", "two", "three")
		})
		connected(t, func(r *rig) { // nor does a shutdown leave half a set
			c := r.put("one", "two", "three")
			r.clock.Advance(at)
			r.begin(func() error { r.s.Close(); return nil }).want(nil)
			c.want(nil)
			r.wantDial(false, "one", "two", "three")
		})
	}
}

func TestPutOnDialWithAFullCard(t *testing.T) {
	connected(t, func(r *rig) {
		before := len(r.m.Frames())
		must(t, os.Mkdir(r.path+tempSuffix, 0o700)) // so that nothing can be saved
		r.put("one", "two", "three").want(ErrNotSaved)
		if len(r.codes(before)) != 0 {
			t.Fatalf("sent %#04x", r.codes(before))
		}
		if r.s.Problem() == nil {
			t.Fatal("no problem shown")
		}
		must(t, os.Remove(r.path+tempSuffix))

		// The card fills up once the presets are being written.
		r.tr.write = func(b []byte) {
			if f, _ := protocol.Decode(b); f.Cmd == cmdPreset && b[10] == 2 {
				os.Mkdir(r.path+tempSuffix, 0o700)
			}
		}
		r.put("one", "two", "three").want(ErrNotSaved)
		r.wantPresets("one", "two", "three")
		r.wantDial(true, "", "", "")
		must(t, os.Remove(r.path+tempSuffix))
	})
}

// holdWrite stops the nth write of the state file from now, when the file is
// there and not yet synced. The machine can then be used by hand.
func (r *rig) holdWrite(n int) (held <-chan struct{}, release func()) {
	h, hold := make(chan struct{}), make(chan struct{})
	r.s.afterRename = func() error {
		if n--; n == 0 {
			close(h)
			<-hold
		}
		return nil
	}
	return h, func() { close(hold) }
}

// A brew is begun at the machine while the state file is being written.
func TestBrewByHandDuringADialWrite(t *testing.T) {
	for _, before := range []bool{false, true} { // the dial was stale before
		for write := 1; write <= 2; write++ {
			if before && write == 2 {
				continue // stale is on disk already, so there is no second write
			}
			t.Run(fmt.Sprintf("write %d, stale before %v", write, before), func(t *testing.T) {
				connected(t, func(r *rig) {
					r.put("one", "two", "three").want(nil)
					if before {
						must(t, r.s.change(func(st *state) { st.Dial.Stale = true }))
					}
					sent := len(r.m.Frames())
					held, release := r.holdWrite(write)
					c := r.put("four", "", "")
					r.until(held, time.Minute)
					first := len(r.m.Frames())
					r.setState(0x22)
					release()
					c.want(ErrNotReady)
					if write == 1 && first != sent {
						t.Fatalf("sent %#04x before the first write", r.codes(sent))
					}
					if after := r.codes(first); len(after) != 0 {
						t.Fatalf("sent %#04x into a brew", after)
					}
					r.wantDial(before, "one", "two", "three")
					r.cancel().want(nil)
					r.boot()
					r.wantDial(before, "one", "two", "three")
					// The mode is put back by the next write, if it was changed.
					if got := r.s.state.Dial.AutoAfter; got != (write == 2) {
						t.Fatalf("autoAfter = %v", got)
					}
				})
			})
		}
	}
}

// The brew can be cancelled while the file is being written, and before that.
func TestCancelBeforeTheDialFrames(t *testing.T) {
	for write := 1; write <= 2; write++ {
		connected(t, func(r *rig) {
			held, release := r.holdWrite(write)
			c := r.put("one", "two", "three")
			r.until(held, time.Minute)
			r.setState(0x22)
			r.cancel().want(nil)
			release()
			c.want(ErrCancelled)
			if n := count(r.codes(0), cmdPreset); n != 0 {
				t.Fatalf("%d presets sent", n)
			}
			r.wantDial(false, "", "", "")
			r.wantSent(0, 0, 1)
			if !r.m.Auto() {
				t.Fatal("left in Pro mode")
			}
		})
	}
	service(t, func(r *rig) { // while it waits for the machine's state
		r.silentAboutItsState()
		c := r.put("one", "two", "three")
		r.clock.Advance(time.Second)
		r.setState(0x10)
		c.want(ErrNotReady)
	})
	service(t, func(r *rig) {
		r.silentAboutItsState()
		c := r.put("one", "two", "three")
		r.clock.Advance(time.Second)
		stop := r.cancel()
		c.want(ErrCancelled)
		r.wantSent(0, 0, 1)
		stop.wait()
		if n := count(r.codes(0), cmdMode); n != 0 {
			t.Fatal("frames were sent")
		}
	})
}

func TestTheLinkIsLostDuringADialSave(t *testing.T) {
	for write := 1; write <= 2; write++ {
		connected(t, func(r *rig) {
			held, release := r.holdWrite(write)
			c := r.put("one", "two", "three")
			r.until(held, time.Minute)
			sent := len(r.m.Frames())
			r.m.DropLink()
			r.clock.Advance(10 * time.Second) // connected again
			release()
			c.want(ErrLinkLost)
			for _, cmd := range r.codes(sent) {
				if cmd != 0x1FA4 && cmd != 0x1F56 {
					t.Fatalf("sent %#04x on the next connection", cmd)
				}
			}
			r.wantDial(false, "", "", "")
		})
	}
}

// The last save fails after the file was replaced, so the disk says that all is
// well. The next write must still mark it stale before its first preset.
func TestStaleIsWrittenAfterAHalfFailedSave(t *testing.T) {
	connected(t, func(r *rig) {
		n := 0
		r.s.afterRename = func() error {
			if n++; n == 3 {
				return errors.New("no sync")
			}
			return nil
		}
		r.put("one", "two", "three").want(ErrNotSaved)
		r.wantDial(true, "", "", "")
		checked := 0
		r.tr.write = func(b []byte) {
			if f, _ := protocol.Decode(b); f.Cmd == cmdPreset {
				data, err := os.ReadFile(r.path)
				must(t, err)
				st, err := parseState(data)
				must(t, err)
				if !st.Dial.Stale {
					t.Error("not stale on disk")
				}
				checked++
			}
		}
		r.put("one", "two", "three").want(nil)
		if checked != 3 {
			t.Fatalf("%d presets", checked)
		}
	})
}

// echoes has the machine show Loading after every session start, as the real one
// may, and runs it.
func (r *rig) echoes(loadingAfter, restAfter time.Duration) {
	r.set(func(b *fakemachine.Behavior) {
		b.SessionLoading, b.LoadingAfter, b.RestAfter = true, loadingAfter, restAfter
	})
	r.play()
}

// brewed brews once and waits until the cup is lifted. From then on the owner
// shows an unasked Loading on this connection.
func (r *rig) brewed() {
	r.Helper()
	r.brew("one").want(nil)
	r.clock.Advance(time.Minute)
	r.wantOutcome(Done)
	r.wantState(protocol.AutoSelector)
}

func TestPutOnDialWhileTheMachineShowsLoading(t *testing.T) {
	for _, brewed := range []bool{false, true} {
		t.Run(fmt.Sprintf("brewed before %v", brewed), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.echoes(0, 0)
				if brewed {
					r.brewed()
				}
				for range 3 {
					before := len(r.m.Frames())
					r.put("one", "two", "three").want(nil)
					r.wantPresets("one", "two", "three")
					r.wantDial(false, "one", "two", "three")
					if !r.m.Auto() {
						t.Fatal("left in Pro mode")
					}
					frames := r.m.Frames()[before:]
					if gap := frames[2].At.Sub(frames[0].At); brewed && gap < 2250*time.Millisecond {
						t.Fatalf("a preset was sent %v after the session start, while Loading was shown", gap)
					}
				}
				// A brew right after it.
				commits := count(r.codes(0), cmdCommit)
				r.brew("two").want(nil)
				if n := count(r.codes(0), cmdCommit); n != commits+1 || r.m.Starts() != n {
					t.Fatalf("%d commits, %d brews", n, r.m.Starts())
				}
			})
		})
	}
	// It comes while the file is being written.
	connected(t, func(r *rig) {
		r.brewedUnplayed()
		r.echoes(1600*time.Millisecond, 2600*time.Millisecond)
		held, release := r.holdWrite(2)
		c := r.put("one", "two", "three")
		r.until(held, time.Minute)
		r.clock.Advance(500 * time.Millisecond)
		r.wantState(protocol.Loading)
		release()
		c.want(nil)
		r.wantDial(false, "one", "two", "three")
	})
}

// brewedUnplayed is brewed on a machine that nothing runs yet.
func (r *rig) brewedUnplayed() {
	r.Helper()
	r.brew("one").want(nil)
	r.setState(0x24)
	r.setState(0x41)
}

func TestLoadingThatDoesNotEnd(t *testing.T) {
	for _, rest := range []time.Duration{6 * time.Second, time.Hour} {
		t.Run(rest.String(), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.brewedUnplayed()
				r.echoes(0, rest)
				c := r.put("one", "two", "three")
				c.want(ErrNotReady)
				if text := c.err.Error(); strings.Contains(text, "Someone") || strings.Contains(text, "Pro mode") == r.m.Auto() {
					t.Fatalf("in Auto mode %v, message = %q", r.m.Auto(), text)
				}
				if want := rest < time.Minute; r.m.Auto() != want {
					t.Fatalf("in Auto mode %v, want %v", r.m.Auto(), want)
				}
				if n := count(r.codes(0), cmdPreset); n != 0 {
					t.Fatalf("%d presets sent", n)
				}
				r.wantDial(false, "", "", "")
			})
		})
	}
}

func TestCancelWhileLoadingIsWaitedFor(t *testing.T) {
	connected(t, func(r *rig) {
		r.brewedUnplayed()
		r.echoes(0, 3*time.Second)
		c := r.put("one", "two", "three")
		r.clock.Advance(2 * time.Second)
		r.wantState(protocol.Loading)
		if !c.running() {
			t.Fatalf("over already: %v", c.err)
		}
		r.cancel().want(nil)
		c.want(ErrCancelled)
		r.wantSent(1, 0, 1)
		if n := count(r.codes(0), cmdPreset); n != 0 || !r.m.Auto() {
			t.Fatalf("%d presets sent, in Auto mode %v", n, r.m.Auto())
		}
		r.wantDial(false, "", "", "")
	})
}
