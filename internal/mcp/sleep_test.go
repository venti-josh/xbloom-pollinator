package mcp

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestStatusOfAMachineLeftAlone(t *testing.T) {
	for code, ready := range map[byte]bool{0x41: true, 0x24: true, 0x1F: false, 0x0C: false, 0x10: false} {
		for _, sleep := range []bool{false, true} {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				r.setState(code)
				r.m.Rest()
				if sleep {
					r.m.Sleep()
				}
				synctest.Wait()
				st := a.status()
				if st.CanStartBrew != ready || (st.MachineState == "unknown") == ready {
					t.Errorf("%#02x, asleep %v: %+v", code, sleep, st)
				}
				if !ready {
					r.wantIn(st.Message, "hasn't said")
				}
			})
		}
	}
}

// The person brews on the page, and the machine is still waking.
func TestStatusWhileSomebodyElseStarts(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		for says, call := range map[string]func() error{
			"written to the dials": func() error {
				return r.svc.PutOnDial(context.Background(), [3]string{"one", "two", "three"}, "owner")
			},
			"being started": func() error {
				token, err := r.svc.BrewToken("one")
				must(r.T, err)
				return r.svc.Brew(context.Background(), "one", token, true, "owner")
			},
		} {
			r.m.Sleep()
			synctest.Wait()
			done := make(chan struct{})
			go func() { call(); close(done) }()
			r.clock.Advance(time.Second)
			st := a.status()
			if st.CanStartBrew {
				t.Errorf("status = %+v", st)
			}
			r.wantIn(st.Message, says)
			must(t, r.svc.Cancel(context.Background()))
			r.until(done)
			r.setState(0x41)
		}
	})
}
