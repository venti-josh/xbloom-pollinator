package link_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func (r *rig) wantMachine(want protocol.State, inferred bool) {
	r.Helper()
	synctest.Wait()
	if s := r.o.Status(); s.Link != link.Connected || s.Machine.State != want || s.StateInferred != inferred {
		r.Fatalf("status = %+v, want state %v, inferred %v", s, want, inferred)
	}
}

func (r *rig) handshake() {
	r.Helper()
	c := r.send(context.Background(), steps(protocol.SessionStart(), protocol.StatusQuery()), nil, 0)
	c.want(nil)
}

func TestASleepingMachine(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		r.m.Weigh(10, 312)
		r.clock.Advance(time.Second)
		r.m.Rest()
		r.wantMachine(protocol.Resting, false)
		r.m.Weigh(10, 313) // still real
		r.clock.Advance(time.Second)
		if w := r.o.Status().Machine.CoffeeG; w != 313 {
			t.Errorf("cup = %v while resting", w)
		}

		r.m.Sleep()
		r.wantMachine(protocol.Asleep, false)
		saw := false // by a call that waits
		c := r.send(context.Background(), steps(protocol.Cancel()), func(e protocol.Event) bool {
			saw = saw || e.Kind == protocol.KindCupWeight
			return false
		}, 3*time.Second)
		r.m.Weigh(0, 0) // 50 g, whatever is there
		r.clock.Advance(4 * time.Second)
		c.want(link.ErrTimeout)
		if w := r.o.Status().Machine.CoffeeG; w != 0 || saw {
			t.Errorf("cup = %v while asleep, passed on %v", w, saw)
		}

		before := r.o.Status()
		r.m.Junk()
		synctest.Wait()
		r.clock.Advance(time.Second)
		if s := r.o.Status(); s != before {
			t.Errorf("after junk: %+v, want %+v", s, before)
		}

		r.handshake()
		r.wantMachine(protocol.Idle, false)
		r.m.Weigh(0, 7)
		r.clock.Advance(time.Second)
		if w := r.o.Status().Machine.CoffeeG; w != 7 {
			t.Errorf("cup = %v when awake again", w)
		}
	})
}

// The fake says that it is awake after every handshake, as the real machine did
// once just after connecting. That says nothing new about one that was not
// asleep.
func TestAwakeIsNoNewsOfAMachineThatWasNotAsleep(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		for code, want := range map[byte]protocol.State{0x01: protocol.Idle, 0x22: protocol.Brewing, 0x1E: protocol.AwaitingConfirm} {
			r.m.SetState(code)
			r.handshake()
			r.wantMachine(want, false)
		}
	})
}

// Woken, a machine that was left armed says so only in its acknowledgement.
func TestWhatTheAcknowledgementSaysOfARestingMachine(t *testing.T) {
	for _, sleep := range []func(r *rig){func(r *rig) { r.m.Rest() }, func(r *rig) { r.m.Sleep() }} {
		owner(t, func(r *rig) {
			r.connected()
			r.m.SetState(0x1F)
			sleep(r)
			r.handshake()
			r.wantMachine(protocol.Armed, true)
		})
		owner(t, func(r *rig) { // but that it is at rest it has to report
			r.connected()
			r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
			sleep(r)
			r.handshake()
			r.wantMachine(protocol.Resting, false)
		})
	}
}

func TestARestEndsTheBrewNote(t *testing.T) {
	for name, sleep := range map[string]func(r *rig){"resting": func(r *rig) { r.m.Rest() }, "asleep": func(r *rig) { r.m.Sleep() }} {
		t.Run(name, func(t *testing.T) {
			owner(t, func(r *rig) {
				r.connected()
				r.m.SetState(0x22)
				synctest.Wait()
				r.m.DropLink()
				r.clock.Advance(5 * time.Second)
				r.wantMachine(protocol.Brewing, false)
				if n := r.o.Status().Note; n != link.NoteBrew {
					t.Fatalf("note = %q", n)
				}
				sleep(r)
				synctest.Wait()
				if n := r.o.Status().Note; n != "" {
					t.Errorf("note = %q", n)
				}
			})
		})
	}
}

func TestWhatAMachineRestedFrom(t *testing.T) {
	want := func(r *rig, from, doing protocol.State) {
		r.Helper()
		synctest.Wait()
		if s := r.o.Status(); s.RestedFrom != from || s.Doing() != doing {
			r.Fatalf("rested from %v, doing %v, want %v, %v (%+v)", s.RestedFrom, s.Doing(), from, doing, s)
		}
	}
	for code, from := range map[byte]protocol.State{
		0x41: protocol.AutoSelector, 0x01: protocol.Idle, 0x24: protocol.Done, 0x1F: protocol.Armed, 0x0C: protocol.Error,
		0x10: protocol.Brewing, 0x1E: protocol.AwaitingConfirm, 0x25: protocol.PresetsSaved, 0x77: protocol.Unknown,
	} {
		known := code == 0x41 || code == 0x01 || code == 0x24
		doing := func(s protocol.State) protocol.State {
			if known {
				return s
			}
			return protocol.Unknown
		}
		owner(t, func(r *rig) {
			r.connected()
			r.m.SetState(code)
			want(r, protocol.Unknown, from)
			r.m.Rest()
			want(r, from, doing(protocol.Resting))
			r.m.Sleep()
			want(r, from, doing(protocol.Asleep))
			r.send(context.Background(), steps(protocol.SessionStart()), nil, 0).want(nil) // it says that it is awake
			want(r, from, doing(protocol.Resting))
			r.m.SetState(0x41)
			want(r, protocol.Unknown, protocol.AutoSelector)
			r.m.Rest()
			want(r, protocol.AutoSelector, protocol.Resting)
			r.m.DropLink()
			want(r, protocol.Unknown, protocol.Unknown)
		})
	}
	owner(t, func(r *rig) { // nothing was reported before, only acknowledged
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		r.connected()
		r.wantMachine(protocol.Idle, true)
		r.m.Rest()
		want(r, protocol.Unknown, protocol.Unknown)
	})
}
