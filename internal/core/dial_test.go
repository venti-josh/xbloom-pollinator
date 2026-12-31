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

// slowDials has every preset take as long as on the real machine.
func (r *rig) slowDials() {
	r.tr.write = func(b []byte) {
		if commandCode(b) == cmdPreset {
			<-r.clock.NewTimer(500 * time.Millisecond).C()
		}
	}
}

func TestPutOnDial(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		r.wantDial(false, "", "", "")
		r.slowDials()
		before := len(r.m.Frames())
		c := r.put("one", "two", "three")
		r.clock.Advance(100 * time.Millisecond)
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
		// As the xBloom app does: the three presets and nothing else.
		if sent, want := r.codes(before), []uint16{cmdPreset, cmdPreset, cmdPreset}; !slices.Equal(sent, want) {
			t.Fatalf("sent %#04x, want %#04x", sent, want)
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
		r.wantState(protocol.Idle)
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
		r.slowDials()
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
	for n := 1; n <= 3; n++ {
		t.Run(fmt.Sprint("frame ", n), func(t *testing.T) {
			connected(t, func(r *rig) {
				r.put("one", "two", "three").want(nil)
				before := len(r.m.Frames())
				r.m.DropAfter(n)
				r.put("four", "", "").want(ErrPresetsNotSaved)
				r.wantOutcome(LinkLost)
				r.wantDial(true, "one", "two", "three")
				r.boot()
				r.wantDial(true, "one", "two", "three")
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
		})
	})
	// The app never sends a preset before the last one is acknowledged, and
	// nobody knows what the machine makes of it.
	t.Run("no acknowledgement", func(t *testing.T) {
		service(t, func(r *rig) {
			r.filter(func(b []byte) [][]byte {
				if commandCode(b) == cmdPreset {
					return nil
				}
				return [][]byte{b}
			})
			r.connect()
			r.put("one", "two", "three").want(ErrPresetsNotSaved)
			r.wantDial(true, "", "", "")
			if n := count(r.codes(0), cmdPreset); n != 1 {
				t.Fatalf("%d presets sent", n)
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
			if count(r.codes(0), cmdPreset) != 1 {
				t.Fatalf("sent %#04x", r.codes(0))
			}
			// The machine hangs, so the next write is refused until it is reset.
			r.put("one", "two", "three").want(ErrNotReady)
		})
	})
	t.Run("someone brews in between", func(t *testing.T) {
		connected(t, func(r *rig) {
			r.slowDials()
			c := r.put("one", "two", "three")
			r.clock.Advance(600 * time.Millisecond)
			r.setState(0x22)
			c.want(ErrPresetsNotSaved)
			r.wantDial(true, "", "", "")
			// The second was on its way already.
			if n := count(r.codes(0), cmdPreset); n > 2 {
				t.Fatalf("%d presets sent", n)
			}
		})
	})
}

// The state file of a version that switched the mode still reads.
func TestStateFileWithAutoAfter(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		if _, err := parseState([]byte(`{"version":1,"settings":{},"dial":{"slots":[null,null,null],"stale":false,"autoAfter":` + value + `}}`)); err != nil {
			t.Error(err)
		}
	}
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
	for at := 100 * time.Millisecond; at < 2*time.Second; at += 200 * time.Millisecond {
		connected(t, func(r *rig) {
			r.slowDials()
			ctx, cancel := context.WithCancel(context.Background())
			c := r.begin(func() error { return r.s.PutOnDial(ctx, [3]string{"one", "two", "three"}, "owner") })
			r.clock.Advance(at)
			cancel()
			c.want(nil)
			r.wantDial(false, "one", "two", "three")
		})
		connected(t, func(r *rig) { // nor does a shutdown leave half a set
			r.slowDials()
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
	connected(t, func(r *rig) {
		r.put("one", "two", "three").want(nil)
		sent := len(r.m.Frames())
		held, release := r.holdWrite(1)
		c := r.put("four", "", "")
		r.until(held, time.Minute)
		r.setState(0x22)
		release()
		c.want(ErrNotReady)
		if after := r.codes(sent); len(after) != 0 {
			t.Fatalf("sent %#04x into a brew", after)
		}
		r.wantDial(false, "one", "two", "three")
		r.cancel().want(nil)
		r.boot()
		r.wantDial(false, "one", "two", "three")
	})
}

// The brew can be cancelled while the file is being written, and before that.
func TestCancelBeforeTheDialFrames(t *testing.T) {
	connected(t, func(r *rig) {
		held, release := r.holdWrite(1)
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
	})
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
		if n := count(r.codes(0), cmdPreset); n != 0 {
			t.Fatal("frames were sent")
		}
	})
}

func TestTheLinkIsLostDuringADialSave(t *testing.T) {
	connected(t, func(r *rig) {
		held, release := r.holdWrite(1)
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

// The last save fails after the file was replaced, so the disk says that all is
// well. The next write must still mark it stale before its first preset.
func TestStaleIsWrittenAfterAHalfFailedSave(t *testing.T) {
	connected(t, func(r *rig) {
		n := 0
		r.s.afterRename = func() error {
			if n++; n == 2 {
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

// recorded has the answers to the presets come when, and in the order in which,
// they came to the xBloom app (docs/protocol.md, "What the app does").
func (r *rig) recorded() {
	acks := 0
	after := func(d time.Duration) { <-r.clock.NewTimer(d).C() }
	r.filter(func(b []byte) [][]byte {
		switch {
		case commandCode(b) == cmdPreset:
			acks++
			after(500 * time.Millisecond)
		case stateOf(b) == 0x43:
			return nil // comes later
		case commandCode(b) == 0x2CF8:
			after(400 * time.Millisecond)
			return [][]byte{stateReport(0x43), b}
		case stateOf(b) == 0x25:
			after(500 * time.Millisecond)
		case stateOf(b) == 0x41 && acks == 3:
			after(3500 * time.Millisecond)
		}
		return [][]byte{b}
	})
}

func TestPutOnDialAsRecordedFromTheApp(t *testing.T) {
	service(t, func(r *rig) {
		r.recorded()
		r.connect()
		began := r.clock.Now()
		r.put("one", "two", "three").want(nil)
		r.wantState(protocol.AutoSelector)
		r.wantDial(false, "one", "two", "three")
		if took := r.clock.Now().Sub(began); took < 5900*time.Millisecond {
			t.Errorf("over after %v, before the machine was at rest", took)
		}
		var at []time.Duration
		for _, f := range r.m.Frames() {
			if commandCode(f.Frame) == cmdPreset {
				at = append(at, f.At.Sub(began).Truncate(100*time.Millisecond))
			}
		}
		if len(at) != 3 || at[1]-at[0] < 500*time.Millisecond || at[2]-at[1] < 500*time.Millisecond {
			t.Errorf("presets at %v", at)
		}
	})
}

// Half a set would leave the machine stuck, so what it reports by itself between
// two presets does not stop the write.
func TestAReportBetweenTwoPresets(t *testing.T) {
	for _, code := range []byte{0x0A, 0x1D} {
		service(t, func(r *rig) {
			first := true
			r.filter(func(b []byte) [][]byte {
				switch {
				case stateOf(b) == 0x43: // the real one says so only after the third
					return nil
				case commandCode(b) == cmdPreset && first:
					first = false
					return [][]byte{stateReport(code), b}
				}
				return [][]byte{b}
			})
			r.connect()
			r.put("one", "two", "three").want(nil)
			r.wantDial(false, "one", "two", "three")
		})
	}
}

// A rest report from just before the first preset does not say that it is over.
func TestNoteAfterALateRestReport(t *testing.T) {
	service(t, func(r *rig) {
		r.filter(func(b []byte) [][]byte {
			switch {
			case commandCode(b) == cmdPreset:
				return [][]byte{stateReport(0x41)}
			case stateOf(b) == 0x43:
				return nil
			}
			return [][]byte{b}
		})
		r.connect()
		c := r.put("one", "two", "three")
		r.clock.Advance(time.Second)
		r.m.DropLink()
		c.want(ErrPresetsNotSaved)
		if got := r.o.Status().Note; got != "Link lost while saving presets" {
			t.Errorf("note = %q", got)
		}
	})
}

// A write that sends nothing does not clear up a doubt from before.
func TestStaleStaysStaleWhenNothingWasSent(t *testing.T) {
	connected(t, func(r *rig) {
		r.put("one", "two", "three").want(nil)
		must(t, r.s.change(func(st *state) { st.Dial.Stale = true }))
		r.s.mu.Lock()
		r.s.unsaved = true // so that it is written again, and can be held
		r.s.mu.Unlock()
		held, release := r.holdWrite(1)
		c := r.put("four", "", "")
		r.until(held, time.Minute)
		r.setState(0x22)
		release()
		c.want(ErrNotReady)
		r.wantDial(true, "one", "two", "three")
	})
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
					r.put("one", "two", "three").want(nil)
					r.wantPresets("one", "two", "three")
					r.wantDial(false, "one", "two", "three")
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
	connected(t, func(r *rig) {
		c := r.loadingDuringADialSave()
		r.clock.Advance(time.Second)
		if n := count(r.codes(0), cmdPreset); n != 0 || !c.running() {
			t.Fatalf("%d presets sent, running %v", n, c.running())
		}
		r.setState(0x41)
		c.want(nil)
		r.wantDial(false, "one", "two", "three")
	})
}

// loadingDuringADialSave begins a dial write, and has the machine show Loading
// while the file is being written.
func (r *rig) loadingDuringADialSave() *call {
	r.Helper()
	r.brewedUnplayed()
	held, release := r.holdWrite(1)
	c := r.put("one", "two", "three")
	r.until(held, time.Minute)
	r.setState(0x1D)
	r.wantState(protocol.Loading)
	release()
	return c
}

// brewedUnplayed is brewed on a machine that nothing runs yet.
func (r *rig) brewedUnplayed() {
	r.Helper()
	r.brew("one").want(nil)
	r.setState(0x24)
	r.setState(0x41)
}

func TestLoadingThatDoesNotEnd(t *testing.T) {
	connected(t, func(r *rig) {
		c := r.loadingDuringADialSave()
		c.want(ErrNotReady)
		if text := c.err.Error(); strings.Contains(text, "Someone") {
			t.Fatalf("message = %q", text)
		}
		if n := count(r.codes(0), cmdPreset); n != 0 {
			t.Fatalf("%d presets sent", n)
		}
		r.wantDial(false, "", "", "")
	})
}

func TestCancelWhileLoadingIsWaitedFor(t *testing.T) {
	connected(t, func(r *rig) {
		c := r.loadingDuringADialSave()
		r.clock.Advance(time.Second)
		if !c.running() {
			t.Fatalf("over already: %v", c.err)
		}
		stop := r.cancel()
		c.want(ErrCancelled)
		r.setState(0x41)
		stop.want(nil)
		r.wantSent(1, 0, 1)
		if n := count(r.codes(0), cmdPreset); n != 0 {
			t.Fatalf("%d presets sent", n)
		}
		r.wantDial(false, "", "", "")
	})
}
