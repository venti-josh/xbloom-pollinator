package fakemachine_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// told are the machine's own words about its state since the last call, and the
// last cup weight, or -1.
func (r *rig) told() (states []protocol.State, cup float64) {
	r.t.Helper()
	cup = -1
	for _, e := range r.events() {
		switch e.Kind {
		case protocol.KindState:
			states = append(states, e.State)
		case protocol.KindCupWeight:
			cup = e.CoffeeG
		}
	}
	return states, cup
}

func (r *rig) wantTold(want ...protocol.State) (cup float64) {
	r.t.Helper()
	got, cup := r.told()
	if len(got) != len(want) {
		r.t.Fatalf("states = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			r.t.Fatalf("states = %v, want %v", got, want)
		}
	}
	return cup
}

func TestItRestsAndSleepsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := fakemachine.NewClock(start, synctest.Wait)
		r := &rig{t, clock, fakemachine.New(clock, t.Errorf)}
		r.m.Set(func(b *fakemachine.Behavior) { b.Nap = 5 * time.Second })
		r.connect()
		ctx, cancel := context.WithCancel(context.Background())
		played := make(chan struct{})
		go func() { r.m.Run(ctx); close(played) }()
		defer func() { cancel(); <-played }()
		synctest.Wait()

		for range 2 { // waking starts the times again
			clock.Advance(4900 * time.Millisecond)
			r.wantTold()
			clock.Advance(200 * time.Millisecond)
			r.wantTold(protocol.Resting)
			clock.Advance(4800 * time.Millisecond)
			r.wantTold()
			clock.Advance(500 * time.Millisecond)
			if cup := r.wantTold(protocol.Asleep); cup != 50 {
				t.Fatalf("cup = %v while asleep, want the frozen 50 g", cup)
			}
			r.write(protocol.SessionStart())
			r.wantTold(protocol.Resting)
			r.write(protocol.StatusQuery())
			r.wantTold(protocol.Idle, protocol.Resting) // the latter means only that it is awake
		}
		r.load()
		clock.Advance(time.Minute)
		if got := r.states(); got != "01 1d 1f" { // the 01 answers the load's handshake
			t.Fatalf("states = %q: an armed machine does not rest", got)
		}
	})
}

func TestRestAndSleepOnDemand(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.m.Rest()
	r.wantTold(protocol.Resting)
	r.write(protocol.SessionStart(), protocol.StatusQuery())
	r.wantTold(protocol.Idle, protocol.Resting)

	r.m.Sleep()
	r.wantTold(protocol.Asleep)
	r.m.Junk()
	n := 0
	for len(r.m.Notifications()) > 0 {
		b := <-r.m.Notifications()
		n += len(b)
		for _, f := range protocol.Split(b) {
			if _, ok := protocol.ParseNotification(f); ok {
				t.Fatalf("% x is a notification", f)
			}
		}
	}
	if n < 5000 {
		t.Fatalf("%d bytes of junk", n)
	}
	r.write(protocol.Cancel(), protocol.StatusQuery())
	if e := r.events(); len(e) != 0 {
		t.Fatalf("answered in its sleep: %+v", e)
	}

	r.m.Set(func(b *fakemachine.Behavior) { b.StaysAsleep = true })
	r.write(protocol.SessionStart(), protocol.StatusQuery())
	r.wantTold()
	r.m.Set(func(b *fakemachine.Behavior) { b.StaysAsleep = false })

	r.m.SetState(0x1F) // what it was doing comes out when it wakes
	r.m.Sleep()
	r.events()
	r.write(protocol.SessionStart(), protocol.StatusQuery())
	r.wantTold(protocol.Resting, protocol.Resting) // an armed one does not say so
	r.m.SetState(0x01)
	r.m.Sleep()
	r.m.SetState(0x41) // someone touches it
	r.wantTold(protocol.Idle, protocol.Asleep, protocol.AutoSelector)
}
