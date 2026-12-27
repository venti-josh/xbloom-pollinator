package core

import (
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// sayingRest has every report of a running brew arrive as a rest.
func sayingRest(b []byte) [][]byte {
	switch stateOf(b) {
	case 0x22, 0x10, 0x23, 0x3B:
		return [][]byte{stateReport(0x41)}
	}
	return [][]byte{b}
}

// back waits until the link is up again and the machine has said something.
func (r *rig) back() {
	r.Helper()
	r.clock.Advance(3 * time.Second)
	if st := r.o.Status(); st.Link != link.Connected || st.StateInferred {
		r.Fatalf("status = %+v", st)
	}
}

// dropped calls test with a machine that brews, whose link was lost and is back,
// and which now says that it rests. The brew was begun here or at the machine.
func dropped(t *testing.T, test func(r *rig)) {
	t.Helper()
	for name, begin := range map[string]func(r *rig){
		"ours":           func(r *rig) { r.brew("one").want(nil) },
		"at the machine": func(r *rig) { r.setState(0x22) },
	} {
		t.Run(name, func(t *testing.T) {
			connected(t, func(r *rig) {
				r.set(func(b *fakemachine.Behavior) { b.BrewTime = 100 * time.Second })
				r.play()
				begin(r)
				r.clock.Advance(2 * time.Second)
				r.filter(sayingRest)
				r.m.DropLink()
				r.back()
				r.wantState(protocol.AutoSelector)
				if !r.m.Brewing() {
					t.Fatal("the machine does not brew")
				}
				test(r)
			})
		})
	}
}

func TestALostLinkDoesNotFreeABrewingMachine(t *testing.T) {
	for name, call := range map[string]func(r *rig) error{
		"brew":    func(r *rig) error { return r.brew("two").wait() },
		"dial":    func(r *rig) error { return r.put("one", "two", "three").wait() },
		"release": func(r *rig) error { return r.s.Release() },
	} {
		t.Run(name, func(t *testing.T) {
			dropped(t, func(r *rig) {
				before := len(r.m.Frames())
				err := call(r)
				wantErr(t, err, ErrNotReady)
				if !strings.Contains(err.Error(), "may still be pouring") {
					t.Fatalf("message = %q", err)
				}
				if sent := r.codes(before); len(sent) != 0 {
					t.Fatalf("sent %#04x into a brew", sent)
				}
				r.wantReleased(false)
			})
		})
	}
}

func TestCancelAfterALostLink(t *testing.T) {
	dropped(t, func(r *rig) {
		_, _, before := r.sent()
		r.cancel().want(nil)
		if _, _, now := r.sent(); now == before || r.m.Brewing() {
			t.Fatal("the brew goes on")
		}
		must(t, r.s.Release())
	})
	dropped(t, func(r *rig) { // without a word about the state it takes its time
		r.filter(lose(0x41))
		c := r.cancel()
		r.clock.Advance(4 * time.Second)
		if !c.running() {
			t.Fatalf("cancel returned %v on the old state", c.err)
		}
		c.want(nil)
	})
	// The rest from before is no answer, nor is a machine that says nothing.
	dropped(t, func(r *rig) {
		r.mute(true)
		r.cancel().want(ErrCancelUnconfirmed)
		wantErr(t, r.s.Release(), ErrNotReady)
	})
}

func TestTheDoubtAfterALostLinkEnds(t *testing.T) {
	dropped(t, func(r *rig) { // stopped at the machine
		r.setState(0x41)
		r.clock.Advance(25 * time.Second)
		wantErr(t, r.s.Release(), ErrNotReady)
		r.clock.Advance(6 * time.Second)
		r.filter(nil)
		r.brew("two").want(nil)
	})
	dropped(t, func(r *rig) { // done
		r.setState(0x24)
		must(t, r.s.Release())
	})
	dropped(t, func(r *rig) { // it still pours
		r.filter(nil)
		r.setState(0x10)
		r.clock.Advance(35 * time.Second)
		wantErr(t, r.s.Release(), ErrBusy)
		r.cancel().want(nil)
		must(t, r.s.Release())
	})
	dropped(t, func(r *rig) { // each drop begins the 30 s anew
		for range 4 {
			r.clock.Advance(20 * time.Second)
			r.m.DropLink()
			r.back()
			wantErr(t, r.s.Release(), ErrNotReady)
		}
		r.m.PowerOff() // for the night
		r.clock.Advance(9 * time.Hour)
		r.m.PowerOn()
		r.clock.Advance(90 * time.Second) // up to a minute until it is found
		r.filter(nil)
		r.brew("two").want(nil)
	})
}

// An answer to the handshake is enough after a lost link, if it holds: a machine
// that pours does not keep quiet for so long.
func TestARestOnlyInferredAfterALostLink(t *testing.T) {
	dropped(t, func(r *rig) {
		r.m.SetState(0x41)
		r.set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		r.m.DropLink()
		r.clock.Advance(3 * time.Second)
		if st := r.o.Status(); st.Link != link.Connected || !st.StateInferred {
			t.Fatalf("status = %+v", st)
		}
		r.clock.Advance(20 * time.Second)
		wantErr(t, r.s.Release(), ErrNotReady)
		r.clock.Advance(12 * time.Second)
		must(t, r.s.Release())
	})
}

// While the link is down no Cancel gets through, but the xBloom app might.
func TestReleaseWithTheLinkDown(t *testing.T) {
	dropped(t, func(r *rig) {
		r.m.PowerOff()
		r.clock.Advance(time.Second)
		must(t, r.s.Release())
		r.wantReleased(true)
		r.m.PowerOn()
		r.clock.Advance(2 * time.Hour) // the release runs out
		r.clock.Advance(5 * time.Second)
		r.wantReleased(false)
		wantErr(t, r.s.Release(), ErrNotReady) // the machine has just come back
		r.clock.Advance(30 * time.Second)
		must(t, r.s.Release())
	})
	silenced(t, func(r *rig) { // the same for a recipe that may be loaded
		wantErr(t, r.s.Release(), ErrNotReady)
		r.m.PowerOff()
		r.clock.Advance(time.Second)
		must(t, r.s.Release())
	})
}

func TestMayBePouring(t *testing.T) {
	want := func(r *rig, want bool) (since time.Time) {
		r.Helper()
		r.clock.Advance(0)
		since, ok := r.s.MayBePouring()
		if ok != want || since.IsZero() == want {
			r.Fatalf("MayBePouring = %v, %v, want %v", since, ok, want)
		}
		return since
	}
	dropped(t, func(r *rig) {
		lost := want(r, true)
		r.wantLoaded(false) // it pours, so it is no longer loaded
		if ago := r.clock.Now().Sub(lost); ago != 3*time.Second {
			t.Fatalf("lost %v ago", ago)
		}
		r.m.PowerOff() // not pouring as far as it says, so this is no new loss
		r.clock.Advance(time.Minute)
		if again := want(r, true); !again.Equal(lost) {
			t.Fatalf("lost at %v, then at %v", lost, again)
		}
		r.m.PowerOn()
		r.clock.Advance(2 * time.Minute)
		want(r, false)
	})
	silenced(t, func(r *rig) { // loaded, which is something else
		if _, ok := r.s.MayBePouring(); ok {
			t.Fatal("pouring")
		}
	})
	connected(t, func(r *rig) { // from commit on it may begin
		r.m.DropAfter(6)
		r.brew("one").want(ErrMayBeBrewing)
		want(r, true)
		r.wantLoaded(true)
	})
	connected(t, func(r *rig) { // a drop at rest is only that
		r.brew("one").want(nil)
		r.setState(0x24)
		r.m.DropLink()
		r.connect()
		want(r, false)
	})
}
