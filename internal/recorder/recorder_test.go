package recorder

import (
	"context"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

var began = time.Date(2026, 1, 2, 8, 0, 0, 0, time.Local)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

type rig struct {
	*testing.T
	clock *fakemachine.Clock
	m     *fakemachine.Machine
	o     *link.Owner
	svc   *core.Service
	dir   string // of the records
	store *brewlog.Store
	end   func() // of the recorder
	water float64
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var one = recipe.Recipe{Name: "One", DoseG: 15, Grind: 60, RPM: 120, Pours: []recipe.Pour{
	{VolumeML: 45, TempC: 92, Pattern: recipe.Spiral, PauseS: 10, FlowRate: 3},
	{VolumeML: 60, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3},
}}

// kitchen runs test with a machine that is on and connected, in a synctest bubble,
// which fails if a goroutine is left over.
func kitchen(t *testing.T, test func(r *rig)) {
	t.Helper()
	dir := t.TempDir()
	recipes := filepath.Join(dir, "recipes")
	must(t, os.Mkdir(recipes, 0o755))
	must(t, os.WriteFile(filepath.Join(recipes, "one.yaml"), one.YAML(), 0o600))
	synctest.Test(t, func(t *testing.T) {
		r := &rig{T: t, dir: filepath.Join(dir, "brews")}
		r.clock = fakemachine.NewClock(began, synctest.Wait)
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.m.StartInAuto()
		r.o = link.NewOwner(r.m, r.clock)
		lib, err := library.Open(recipes)
		must(t, err)
		r.svc, err = core.New(lib, r.o, filepath.Join(dir, "state.json"), r.clock)
		must(t, err)
		r.store = brewlog.Open(r.dir)

		recording, end := context.WithCancel(context.Background())
		recorded := make(chan struct{})
		go func() { Run(recording, r.svc, r.o, r.store, r.clock); close(recorded) }()
		r.end = func() { end(); <-recorded }
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { r.o.Run(ctx); close(ended) }()
		defer func() {
			closed := make(chan struct{})
			go func() { r.svc.Close(); close(closed) }()
			r.until(closed)
			r.end()
			cancel()
			<-ended
		}()
		r.clock.Advance(3 * time.Second)
		if st := r.o.Status(); st.Link != link.Connected {
			t.Fatalf("link = %v", st.Link)
		}
		test(r)
	})
}

func (r *rig) until(c <-chan struct{}) {
	r.Helper()
	for range 900 {
		synctest.Wait()
		select {
		case <-c:
			return
		default:
			r.clock.Advance(100 * time.Millisecond)
		}
	}
	r.Fatal("still running after 90 s")
}

// brew starts a brew through the core and returns once the machine brews.
func (r *rig) brew(author string) {
	r.Helper()
	token, err := r.svc.BrewToken("one")
	must(r.T, err)
	done := make(chan struct{})
	go func() { err = r.svc.Brew(context.Background(), "one", token, true, author); close(done) }()
	r.until(done)
	must(r.T, err)
	r.water = 0
}

// atMachine starts one with the dial.
func (r *rig) atMachine() {
	r.state(0x1E)
	r.state(0x22)
	r.water = 0
}

func (r *rig) state(code byte) {
	synctest.Wait()
	r.m.SetState(code)
	synctest.Wait()
}

// idle lets the machine weigh for so many seconds, with no water running.
func (r *rig) idle(seconds float64) { r.pour(0, seconds) }

func (r *rig) pour(perSecond, seconds float64) {
	for range int(math.Round(seconds * 10)) {
		r.clock.Advance(100 * time.Millisecond)
		r.water += perSecond / 10
		r.m.Weigh(r.water, max(r.water-30, 0))
	}
	synctest.Wait()
}

// all plays the recipe to its end.
func (r *rig) all() {
	r.idle(20)
	r.pour(3, 15)
	r.idle(10)
	r.pour(3, 20)
	r.idle(5)
	r.state(0x24)
}

func (r *rig) only() brewlog.Record {
	r.Helper()
	synctest.Wait()
	list, unreadable, err := r.store.List()
	must(r.T, err)
	if len(list) != 1 || len(unreadable) > 0 {
		r.Fatalf("%d records, unreadable %v", len(list), unreadable)
	}
	rec, err := brewlog.Open(r.dir).Get(list[0].ID)
	must(r.T, err)
	return rec
}

func (r *rig) wantOutcome(rec brewlog.Record, want brewlog.Outcome) {
	r.Helper()
	if rec.Outcome != want || (want == brewlog.Incomplete) != (rec.Reason != "") || rec.Ended.IsZero() {
		r.Fatalf("outcome %q (%q), ended %v, want %q", rec.Outcome, rec.Reason, rec.Ended, want)
	}
}

func TestBrewFromThePage(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		at := r.clock.Now()
		r.all()
		rec := r.only()
		r.wantOutcome(rec, brewlog.Finished)
		if rec.By != brewlog.Owner || rec.Recipe == nil || rec.Recipe.ID != "one" || rec.Recipe.Grind != 60 || rec.Revision == "" || rec.Dials != nil {
			t.Errorf("by %q, %+v at %q, dials %v", rec.By, rec.Recipe, rec.Revision, rec.Dials)
		}
		if at.Sub(rec.Started) > 200*time.Millisecond || rec.Ended.Sub(rec.Started).Round(time.Second) != 70*time.Second {
			t.Errorf("from %v to %v", rec.Started, rec.Ended)
		}
		p := rec.Derived.Pours
		if len(p) != 2 || math.Abs(p[0].Grams-45) > 0.6 || math.Abs(p[1].Grams-60) > 0.6 || p[0].PauseMS == nil || math.Abs(float64(*p[0].PauseMS)-10000) > 400 {
			t.Errorf("pours = %+v", p)
		}
		if rec.Derived.WaterG != 105 || rec.Derived.CupG != 75 || len(rec.Samples.Water) < 690 {
			t.Errorf("%v g, %v g, %d readings", rec.Derived.WaterG, rec.Derived.CupG, len(rec.Samples.Water))
		}
		ev := rec.Samples.Events
		if len(ev) < 2 || ev[0].State != 0x22 || ev[0].MS != 0 || ev[len(ev)-1].State != 0x24 {
			t.Errorf("events = %+v", ev)
		}
		// The cup is lifted, and nothing more is written.
		r.state(0x41)
		r.idle(60)
		if again := r.only(); len(again.Samples.Water) != len(rec.Samples.Water) {
			t.Error("it goes on after the coffee was ready")
		}
	})
}

func TestBrewFromAnAgent(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("agent:helper")
		r.all()
		if rec := r.only(); rec.By != "agent:helper" {
			t.Errorf("by %q", rec.By)
		}
	})
}

func TestBrewAtTheMachine(t *testing.T) {
	kitchen(t, func(r *rig) {
		done := make(chan struct{})
		var err error
		go func() {
			err = r.svc.PutOnDial(context.Background(), [3]string{"one", "one", "one"}, "owner")
			close(done)
		}()
		r.until(done)
		must(t, err)
		r.idle(5)
		r.atMachine()
		r.all()
		rec := r.only()
		r.wantOutcome(rec, brewlog.Finished)
		if rec.By != brewlog.AtMachine || rec.Recipe != nil || rec.Partway {
			t.Errorf("by %q, recipe %+v, partway %v", rec.By, rec.Recipe, rec.Partway)
		}
		if len(rec.Dials) != 3 || rec.Dials[1].Dial != "B" || rec.Dials[1].Recipe.Name != "One" {
			t.Errorf("dials = %+v", rec.Dials)
		}
	})
}

func TestTwoBrews(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.all()
		r.state(0x41)
		r.idle(40)
		r.atMachine()
		r.all()
		list, _, _ := r.store.List()
		if len(list) != 2 || list[0].By != brewlog.AtMachine || list[1].By != brewlog.Owner || list[0].Derived.WaterG != 105 {
			t.Fatalf("records = %+v", list)
		}
	})
}

func TestCancelled(t *testing.T) {
	for _, by := range []string{"owner", "machine"} {
		t.Run(by, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				if by == "owner" {
					r.brew("owner")
				} else {
					r.atMachine()
				}
				r.idle(20)
				r.pour(3, 8)
				done := make(chan struct{})
				go func() { r.svc.Cancel(context.Background()); close(done) }()
				r.until(done)
				at := r.clock.Now()
				r.water = 0
				r.idle(5) // the cup is lifted
				rec := r.only()
				r.wantOutcome(rec, brewlog.Cancelled)
				if at.Sub(rec.Ended).Abs() > 2*time.Second || rec.Derived.CupG != 0 && rec.Derived.WaterG < 23 || len(rec.Derived.Pours) != 1 || rec.By != by {
					t.Errorf("ended %v, cancelled %v, by %q, %+v", rec.Ended, at, rec.By, rec.Derived)
				}
			})
		})
	}
}

func TestStoppedAtTheMachine(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 8)
		r.state(0x41)
		at := r.clock.Now()
		water := r.water
		r.water = 0
		r.idle(35)
		rec := r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if !rec.Ended.Equal(at) || math.Abs(rec.Derived.WaterG-water) > 0.1 {
			t.Errorf("ended %v, want %v; %+v", rec.Ended, at, rec.Derived)
		}
	})
}

func TestStrayRest(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(5)
		r.state(0x41)
		r.idle(5)
		r.state(0x22)
		r.all()
		r.wantOutcome(r.only(), brewlog.Finished)
	})
}

func TestMachineError(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 8)
		r.state(0x0C)
		r.idle(30)
		r.state(0x41)
		r.idle(3)
		rec := r.only()
		r.wantOutcome(rec, brewlog.Failed)
		if rec.ErrorCode != 0x0C {
			t.Errorf("code = %#x", rec.ErrorCode)
		}
	})
}

func TestGoesOnAfterAnError(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(5)
		r.state(0x0F)
		r.idle(60)
		r.state(0x22)
		r.all()
		rec := r.only()
		r.wantOutcome(rec, brewlog.Finished)
		if rec.ErrorCode != 0 || len(rec.Derived.Pours) != 2 {
			t.Errorf("code %#x, %+v", rec.ErrorCode, rec.Derived)
		}
	})
}

func TestLinkLostAndBack(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 8)
		r.m.DropLink()
		r.clock.Advance(4 * time.Second)
		r.water += 12
		r.pour(3, 3)
		r.idle(10)
		r.pour(3, 20)
		r.state(0x24)
		rec := r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if rec.By != brewlog.Owner || rec.Recipe == nil || rec.Derived.WaterG != 105 || len(rec.Derived.Pours) != 2 {
			t.Errorf("by %q, %+v", rec.By, rec.Derived)
		}
	})
}

func TestLinkLostForGood(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		at := r.clock.Now()
		r.m.PowerOff()
		r.clock.Advance(11 * time.Minute)
		rec := r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if rec.Ended.Sub(at).Abs() > time.Second {
			t.Errorf("ended %v, want %v", rec.Ended, at)
		}
	})
}

func TestSeenFromPartWay(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.m.PowerOff()
		r.clock.Advance(5 * time.Second)
		r.m.PowerOn()
		r.m.SetState(0x22)
		r.clock.Advance(90 * time.Second)
		r.water = 60
		r.pour(3, 15)
		r.state(0x24)
		rec := r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if !rec.Partway || rec.By != "" || rec.Derived.MissedG < 50 {
			t.Errorf("partway %v, by %q, %+v", rec.Partway, rec.By, rec.Derived)
		}
	})
}

func TestSwappedNotifications(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.state(0x22)
		r.state(0x1E) // which came first
		r.all()
		r.wantOutcome(r.only(), brewlog.Finished)
	})
}

func TestStoppedInTheMiddle(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 15)
		if got, ok := r.store.Running(); !ok || got.Derived.WaterG < 40 {
			t.Errorf("the page sees %v g, running %v", got.Derived.WaterG, ok)
		}
		// Without warning, as when the power goes: at most the last 10 s are lost.
		rec := r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if rec.Derived.WaterG < 15 {
			t.Errorf("%v g are on the card", rec.Derived.WaterG)
		}
		r.end() // in order
		rec = r.only()
		r.wantOutcome(rec, brewlog.Incomplete)
		if rec.Derived.WaterG != 45 {
			t.Errorf("%v g", rec.Derived.WaterG)
		}
	})
}

func TestCardThatCannotBeWritten(t *testing.T) {
	kitchen(t, func(r *rig) {
		must(t, os.RemoveAll(r.dir))
		must(t, os.WriteFile(r.dir, nil, 0o600)) // a file where the folder should be
		r.brew("owner")
		r.all()
		r.idle(1)
		if a, _ := r.svc.Activity(); a.Outcome != core.Done {
			t.Errorf("the brew ended as %q", a.Outcome)
		}
		if r.o.Status().Link != link.Connected || r.store.Problem() == nil {
			t.Errorf("link %v, problem %v", r.o.Status().Link, r.store.Problem())
		}
		must(t, os.Remove(r.dir))
		r.idle(70) // it tries again, though the machine never stops weighing
		r.wantOutcome(r.only(), brewlog.Finished)
	})
}

// The core can't tell the second from the first going on.
func TestDialRightAfterABrewWasStopped(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 8)
		r.state(0x41)
		r.idle(10)
		r.atMachine()
		r.all()
		r.idle(1)
		list, _, err := r.store.List()
		must(t, err)
		if len(list) != 2 {
			t.Fatalf("%d records", len(list))
		}
		if b := list[1]; b.By != brewlog.Owner || b.Outcome != brewlog.Incomplete {
			t.Errorf("the first = %+v", b)
		}
		if b := list[0]; b.By != brewlog.AtMachine || b.Recipe != nil {
			t.Errorf("the second was begun by %q, with recipe %v", b.By, b.Recipe)
		}
	})
}

// It may be the recipe that was sent, or a dial.
func TestBrewAfterAStartNobodyConfirmed(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		token, err := r.svc.BrewToken("one")
		must(t, err)
		done := make(chan struct{})
		go func() { err = r.svc.Brew(context.Background(), "one", token, true, "agent:x"); close(done) }()
		r.until(done)
		if err == nil || !r.svc.MayBeLoaded() {
			t.Fatalf("not the case that is meant: %v, loaded %v", err, r.svc.MayBeLoaded())
		}
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = false })
		r.atMachine()
		r.all()
		r.idle(1)
		if b := r.only(); b.By != "" || b.Recipe != nil || len(b.Dials) != 0 {
			t.Errorf("begun by %q, recipe %v, %d dials", b.By, b.Recipe, len(b.Dials))
		}
	})
}

func TestStoppedWhileItRests(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.brew("owner")
		r.idle(20)
		r.pour(3, 10)
		r.state(0x41)
		r.idle(8)
		r.end()
		b := r.only()
		r.wantOutcome(b, brewlog.Incomplete)
		if took := b.Ended.Sub(b.Started).Seconds(); took > 32 {
			t.Errorf("it took %.0f s, with the rest after it", took)
		}
	})
}

func TestNoRecordWithoutABrew(t *testing.T) {
	kitchen(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoWater = true })
		token, err := r.svc.BrewToken("one")
		must(t, err)
		done := make(chan struct{})
		go func() { r.svc.Brew(context.Background(), "one", token, true, "owner"); close(done) }()
		r.until(done)
		r.idle(60)
		if list, _, _ := r.store.List(); len(list) != 0 {
			t.Errorf("records = %+v", list)
		}
	})
}
