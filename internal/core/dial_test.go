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
)

func (r *rig) wantPresets(ids ...string) {
	r.Helper()
	want, err := protocol.SavePresets(testRecipe(ids[0]), testRecipe(ids[1]), testRecipe(ids[2]))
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
