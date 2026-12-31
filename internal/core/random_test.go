package core

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

var randomRuns = flag.Int("random", 25, "how many random runs TestRandomUse makes")

// TestRandomUse has people, agents and a bad link do things in any order, with
// stray resting states in between, and looks at what the machine then does.
func TestRandomUse(t *testing.T) {
	for seed := range *randomRuns {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { connected(t, func(r *rig) { r.useAtRandom(uint64(seed)) }) })
	}
}

func (r *rig) useAtRandom(seed uint64) {
	rnd := rand.New(rand.NewPCG(seed, 1))
	r.set(func(b *fakemachine.Behavior) { b.BrewTime = 60 * time.Second })
	if seed%2 == 1 { // a machine that goes to rest far sooner than the real one
		r.set(func(b *fakemachine.Behavior) { b.Nap = 40 * time.Second })
	}
	r.play()
	// Two strays are believed, as is known, so there are none of them here: one in a
	// brew that was begun at the machine and kept its link, and one that no other
	// report contradicts for 30 s, as after the last one of a brew.
	var strays, byHand atomic.Bool
	r.filter(func(b []byte) [][]byte { // runs on one goroutine at a time
		if stateOf(b) == 0x22 && !byHand.Load() && strays.Swap(false) {
			return [][]byte{b, stateReport(0x41)}
		}
		return [][]byte{b}
	})
	// A load or a preset that reaches a brewing machine is what must not happen.
	// The write is seen just before the machine takes it.
	r.tr.mu.Lock()
	r.tr.write = func(b []byte) {
		if commandCode(b) == cmdCommit {
			byHand.Store(false)
		}
		for _, bad := range []uint16{cmdRecipe, cmdPreset, cmdMode} {
			if commandCode(b) == bad && r.m.Brewing() {
				r.Errorf("sent %#04x into a brew", bad)
			}
		}
	}
	r.tr.mu.Unlock()

	var calls []*call
	for range 40 {
		what := rnd.IntN(12)
		switch what {
		case 0, 1, 2:
			calls = append(calls, r.brew([]string{"one", "two"}[rnd.IntN(2)]))
		case 3:
			calls = append(calls, r.put("one", "two", "three"))
		case 4, 5:
			for _, c := range calls { // so that only what came before can pour
				c.wait()
			}
			calls = nil
			starts := r.m.Starts()
			if r.cancel().wait() == nil {
				r.clock.Advance(30 * time.Second)
				if r.m.Brewing() || r.m.Starts() != starts {
					r.Fatal("it pours after a cancel that was confirmed")
				}
			}
		case 6:
			up := r.o.Status().Link == link.Connected
			if r.s.Release() == nil {
				if up && r.m.Brewing() {
					r.Fatal("let go of a brewing machine")
				}
				r.clock.Advance(time.Second)
				must(r.T, r.s.Acquire())
			}
		case 7, 8:
			r.m.DropLink()
		case 9:
			strays.Store(true)
		case 10:
			if !r.m.Brewing() && rnd.IntN(2) == 0 { // someone brews at the machine
				r.s.mu.Lock()
				o := r.s.op
				before := o == nil || o.kind == KindBrew && r.s.loaded == nil
				r.s.mu.Unlock()
				if before { // also while ours sends its first frames
					byHand.Store(true)
					r.setState(0x22)
				}
			}
		case 11:
			r.m.PowerOff()
			r.clock.Advance(time.Duration(rnd.IntN(5000)) * time.Millisecond)
			r.m.PowerOn()
		}
		r.clock.Advance(time.Duration(rnd.IntN(15000)) * time.Millisecond)
	}
	for _, c := range calls {
		c.wait()
	}
	// Whatever happened, it can be used again without a cancel.
	r.clock.Advance(4 * time.Minute)
	if r.o.Status().Machine.State == protocol.SavingPresets { // RETRY, after a drop
		r.m.PowerOff()
		r.clock.Advance(time.Second)
		r.m.PowerOn()
		r.clock.Advance(2 * time.Minute)
	}
	token := r.token("one")
	if err := r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "owner") }).wait(); err != nil {
		r.Fatalf("stuck: %v (%+v, may be loaded %v)", err, r.o.Status(), r.s.MayBeLoaded())
	}
}
