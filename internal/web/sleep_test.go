package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
)

func TestAMachineLeftAlone(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Rest()
		r.clock.Advance(0)
		r.wantWords(r.get("/"), "Ready to brew")

		r.m.Sleep()
		r.m.Weigh(0, 0) // 50 g, whatever is there
		r.clock.Advance(0)
		before := len(r.m.Frames())
		page := r.get("/")
		r.wantWords(page, "Asleep", "It wakes when you brew.")
		r.wantNoWords(page, "50 g", "Not sure")
		form := r.consent("one")
		if n := len(r.m.Frames()); n != before {
			t.Fatal("looking at the page woke the machine")
		}
		r.post("/brew", form)
		r.wantBrews(1)
	})
}

// What the machine was doing as it went to rest may still be so.
func TestAMachineThatWasBusyBeforeItRested(t *testing.T) {
	for code, ready := range map[byte]bool{0x41: true, 0x24: true, 0x1F: false, 0x0C: false, 0x10: false} {
		for _, sleep := range []bool{false, true} {
			site(t, func(r *rig) {
				r.setState(code)
				r.m.Rest()
				if sleep {
					r.m.Sleep()
				}
				r.clock.Advance(0)
				page, status := r.get("/"), r.get("/api/status")
				if ready {
					r.wantNoWords(page, "Not sure")
					if !strings.Contains(status, `"cancel":false`) || !strings.Contains(status, `"ready":true`) {
						t.Errorf("%#02x, asleep %v: %s", code, sleep, status)
					}
					return
				}
				r.wantWords(page, "Not sure what the machine is doing", "Cancel")
				r.wantNoWords(page, "Ready to brew", "Asleep")
				// deploy/on-pi.sh goes by these.
				if !strings.Contains(status, `"cancel":true`) || !strings.Contains(status, `"machine":"unknown"`) || !strings.Contains(status, `"ready":false`) {
					t.Errorf("%#02x, asleep %v: %s", code, sleep, status)
				}
			})
		}
	}
}

// A brew or a dial write that an agent asked for shows from its beginning, not
// only when the machine has woken.
func TestAnAgentWakesTheMachine(t *testing.T) {
	for name, c := range map[string]struct {
		says string
		call func(r *rig) error
	}{
		"brew": {"Starting the brew", func(r *rig) error {
			token, err := r.svc.BrewToken("one")
			must(r.T, err)
			return r.svc.Brew(context.Background(), "one", token, true, "agent:x")
		}},
		"dial": {"Preparing to write the dials", func(r *rig) error {
			return r.svc.PutOnDial(context.Background(), [3]string{"one", "two", "three"}, "agent:x")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			site(t, func(r *rig) {
				must(t, r.svc.SetSettings(core.Settings{AgentStartEnabled: true}))
				r.m.Sleep()
				r.clock.Advance(0)
				done := make(chan struct{})
				var err error
				go func() { err = c.call(r); close(done) }()
				r.clock.Advance(time.Second)
				page := r.get("/")
				r.wantWords(page, c.says, "Cancel")
				r.wantNoWords(page, "Ready to brew", "Asleep")
				r.post("/cancel", url.Values{})
				r.until(done)
				if !errors.Is(err, core.ErrCancelled) {
					t.Errorf("err = %v", err)
				}
				r.wantBrews(0)
			})
		})
	}
}
