package link_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// taken returns what has come so far, and whether the channel is still open.
func taken(c <-chan link.Heard) (list []link.Heard, open bool) {
	for {
		synctest.Wait()
		select {
		case h, ok := <-c:
			if !ok {
				return list, false
			}
			list = append(list, h)
		default:
			return list, true
		}
	}
}

func TestListenHearsEveryWeight(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		heard, stop := r.o.Listen(100)
		defer stop()
		for i := range 10 {
			r.clock.Advance(50 * time.Millisecond)
			r.m.Weigh(float64(i+1), 0)
		}
		var water []float64
		list, _ := taken(heard)
		for _, h := range list {
			if h.Event.Kind == protocol.KindWaterWeight {
				water = append(water, h.Event.WaterG)
				if want := r.clock.Now().Add(-time.Duration(10-len(water)) * 50 * time.Millisecond); !h.At.Equal(want) {
					t.Errorf("reading %d at %v, want %v", len(water), h.At, want)
				}
			}
		}
		if len(water) != 10 || water[9] != 10 {
			t.Errorf("water = %v", water)
		}
	})
}

func TestListenerThatDoesNotReadHoldsNothingUp(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		heard, stop := r.o.Listen(4)
		defer stop()
		for i := range 10 { // each a water and a cup weight
			r.m.Weigh(float64(i+1), 0)
		}
		synctest.Wait()
		if got := r.o.Status().Machine.WaterG; got != 10 {
			t.Errorf("the owner is at %v g", got)
		}
		list, _ := taken(heard)
		if len(list) != 4 || list[3].Missed != 0 {
			t.Fatalf("heard = %+v", list)
		}
		r.m.Weigh(11, 0)
		if list, _ = taken(heard); len(list) != 2 || list[0].Missed != 16 || list[1].Missed != 0 {
			t.Errorf("heard = %+v", list)
		}
	})
}

func TestListenHearsOfALostLinkAndTheEnd(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		heard, stop := r.o.Listen(100)
		defer stop()
		r.m.SetState(0x22)
		r.m.DropLink()
		list, open := taken(heard)
		if !open || len(list) < 2 || list[0].Event.Raw != 0x22 || !list[1].Lost {
			t.Fatalf("heard = %+v, open %v", list, open)
		}
		r.clock.Advance(3 * time.Second)
		taken(heard)
		r.stop()
		if _, open := taken(heard); open {
			t.Error("still open after Run has ended")
		}
		if late, _ := r.o.Listen(1); late != nil {
			if _, open := <-late; open {
				t.Error("a listener that comes after the end waits for ever")
			}
		}
	})
}

func TestListenStops(t *testing.T) {
	owner(t, func(r *rig) {
		r.connected()
		heard, stop := r.o.Listen(100)
		stop()
		stop()
		r.m.Weigh(1, 1)
		if list, open := taken(heard); open || len(list) != 0 {
			t.Errorf("heard = %+v, open %v", list, open)
		}
	})
}
