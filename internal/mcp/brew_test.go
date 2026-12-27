package mcp

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func TestBrewNeedsConfirmation(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		r.silent(func() {
			for name, value := range map[string]any{"false": false, "a string": "true", "a number": 1, "null": nil, "a list": []bool{true}} {
				in := r.brewArgs("one")
				in["person_confirmed_cup_and_water"] = value
				p := a.call("start_brew", in)
				if value == false {
					r.wantIn(p.fails(core.ErrNotConfirmed.Message)[1], "ask the person")
				} else if len(p.fails("")) == 0 {
					t.Errorf("%s: no text", name)
				}
			}
			for _, key := range []string{"person_confirmed_cup_and_water", "revision", "recipe_id"} {
				in := r.brewArgs("one")
				delete(in, key)
				r.wantIn(a.call("start_brew", in).fails("")[0], key)
			}
		})
		r.wantBrews(0)
		a.call("start_brew", r.brewArgs("one")).ok(nil)
		r.wantBrews(1)
	})
}

func TestBrewOfAChangedRecipe(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		in := r.brewArgs("one")
		r.edit("one")
		r.silent(func() {
			r.wantIn(a.call("start_brew", in).fails(core.ErrRecipeChanged.Message)[1], "get_recipe", "ask them again")
			in["revision"] = ""
			a.call("start_brew", in).fails(core.ErrRecipeChanged.Message)
			in["recipe_id"] = "none"
			a.call("start_brew", in).fails(core.ErrNoRecipe.Message)
		})
		a.call("start_brew", r.brewArgs("one")).ok(nil) // a refusal is no brew
		r.wantBrews(1)
	})
}

func TestAgentStartsSwitchedOff(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		kitchen(t, func(r *rig) {
			a := r.agent("claude")
			defer a.Close()
			r.allow(false)
			r.silent(func() {
				r.wantIn(a.call("start_brew", r.brewArgs("one")).fails(core.ErrAgentStartOff.Message)[1], "Only the owner")
			})
			if st := a.status(); st.CanStartBrew || st.AgentsMayStart {
				t.Errorf("status = %+v", st)
			}
		})
	})
	for stage := range stages {
		t.Run(stage, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				p := r.reach(stage, a)
				r.allow(false)
				r.wantIn(p.fails("")[1], "Only the owner")
				r.wantStopped(stage)
			})
		})
	}
}

func TestTwoStartsAtOnce(t *testing.T) {
	kitchen(t, func(r *rig) {
		a, b := r.agent("claude"), r.agent("other")
		defer a.Close()
		defer b.Close()
		first := a.begin("start_brew", r.brewArgs("one"))
		same := a.begin("start_brew", r.brewArgs("one"))
		other := b.begin("start_brew", r.brewArgs("two"))
		same.fails("A brew is being started. Wait for it, or cancel it.")
		other.fails("A brew is being started. Wait for it, or cancel it.")
		first.ok(nil)
		r.wantBrews(1)
		b.call("start_brew", r.brewArgs("two")).fails("The machine is brewing. Wait until it is done.")
		r.wantBrews(1)
	})
}

// A repeat after a lost answer comes with the old confirmation, and can come when
// the machine is ready again and the cup is full.
func TestOneConfirmationOneBrew(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		r.play(func() {
			in := r.brewArgs("one")
			a.call("start_brew", in).ok(nil)
			a.call("start_brew", in).fails("")
			r.clock.Advance(5 * time.Minute)
			if st := r.o.Status().Machine.State; st != protocol.AutoSelector {
				t.Fatalf("state = %v", st)
			}
			for range 3 {
				r.wantIn(a.call("start_brew", in).fails("")[1], "machine_status", "ask the person again")
			}
			r.wantBrews(1)

			// Another conversation has its own confirmation.
			b := r.agent("other")
			defer b.Close()
			b.call("start_brew", r.brewArgs("two")).ok(nil)
			r.clock.Advance(5 * time.Minute)
			a.call("start_brew", in).fails("")
			r.wantBrews(2)

			if st := a.status(); !st.CanStartBrew || st.LastActivity.Outcome != "done" {
				t.Errorf("status = %+v, %+v", st, st.LastActivity)
			}
			a.call("start_brew", in).ok(nil)
			r.wantBrews(3)
		})
	})
}

// A status from while the brew was being started doesn't tell what became of it.
func TestStatusDuringAStart(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		p := a.begin("start_brew", r.brewArgs("one"))
		st := a.status()
		r.wantIn(st.Message, "A brew is being started")
		if !p.running() || st.CanStartBrew {
			t.Fatalf("status = %+v", st)
		}
		p.ok(nil)
		r.play(func() { r.clock.Advance(5 * time.Minute) })
		a.call("start_brew", r.brewArgs("one")).fails("")
		r.wantBrews(1)
	})
}

func TestCancelDuringAStart(t *testing.T) {
	for stage := range stages {
		t.Run(stage, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				p := r.reach(stage, a)
				a.begin("cancel_brew", nil).ok(nil) // in the same session
				p.fails(core.ErrCancelled.Message)
				r.clock.Advance(time.Minute)
				r.wantStopped(stage)
				if st := a.status(); !st.CanStartBrew || st.RecipeMayBeLoaded || st.LastActivity.Outcome != "cancelled" {
					t.Errorf("status = %+v", st)
				}
			})
		})
	}
}

func TestCancel(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		r.allow(false) // cancelling is always allowed
		a.call("cancel_brew", nil).ok(nil)
		r.setState(0x24)
		r.m.SetState(0x10)
		a.call("cancel_brew", nil).ok(nil)
		if sent := r.codes(0); sent[len(sent)-1] != cmdCancel {
			t.Errorf("sent %#04x", sent)
		}
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		r.setState(0x10)
		a.call("cancel_brew", nil).fails("")
	})
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		r.setState(0x10)
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		a.call("cancel_brew", nil).fails(core.ErrCancelUnconfirmed.Message)
	})
}

// Whatever goes wrong, one call sends one commit at the most, and the agent is
// told not to repeat it.
func TestOneAttempt(t *testing.T) {
	for name, c := range map[string]struct {
		spoil   func(r *rig)
		commits int
	}{
		"no water":             {func(r *rig) { r.m.Set(func(b *fakemachine.Behavior) { b.NoWater = true }) }, 1},
		"commit is lost":       {func(r *rig) { r.m.Set(func(b *fakemachine.Behavior) { b.SwallowCommit = true }) }, 1},
		"link lost in loading": {func(r *rig) { r.m.DropAfter(2) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				c.spoil(r)
				texts := a.call("start_brew", r.brewArgs("one")).fails("")
				r.wantIn(texts[1], "Don't call start_brew again by yourself", "machine_status")
				r.clock.Advance(time.Minute)
				commits := 0
				for _, code := range r.codes(0) {
					if code == cmdCommit {
						commits++
					}
				}
				if commits != c.commits || r.m.Starts() != 0 {
					t.Errorf("%d commits, %d brews", commits, r.m.Starts())
				}
				a.call("start_brew", r.brewArgs("one")).fails("")
			})
		})
	}
}

func TestDials(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		states := func() (list [3]string) {
			t.Helper()
			var d dialOut
			a.call("get_dial", nil).ok(&d)
			for i, slot := range d.Dials {
				list[i] = slot.Dial + " " + slot.State + " " + slot.RecipeID + " " + slot.Library
			}
			return list
		}
		if got := states(); got != [3]string{"A unknown  ", "B unknown  ", "C unknown  "} {
			t.Errorf("dials = %q", got)
		}
		r.silent(func() {
			texts := a.call("set_dial_presets", args{"a": "one"}).fails((&core.SlotsUnknownError{Slots: []core.Slot{core.B, core.C}}).Error())
			if texts[1] != `{"unknown_dials":["B","C"]}` {
				t.Errorf("texts = %q", texts)
			}
			a.call("set_dial_presets", args{"a": "none", "b": "two", "c": "three"}).fails(core.ErrNoRecipe.Message)
		})
		a.call("set_dial_presets", args{"a": "one", "b": "two", "c": "three"}).ok(nil)
		r.edit("one")
		must(t, r.lib.Delete("two", "owner"))
		if got := states(); got != [3]string{"A known one edited", "B known two deleted", "C known three same"} {
			t.Errorf("dials = %q", got)
		}
		a.call("set_dial_presets", args{"c": "four", "b": ""}).ok(nil)
		if got := states(); got != [3]string{"A known one edited", "B known two deleted", "C known four same"} {
			t.Errorf("dials = %q", got)
		}
		if last := a.status().LastActivity; last.Kind != "dial" || last.By != "agent:claude" || last.Dials[2] != "four" {
			t.Errorf("activity = %+v", last)
		}
		presets := 0
		for _, c := range r.codes(0) {
			if c == cmdPreset {
				presets++
			}
		}
		if presets != 6 || r.m.Starts() != 0 {
			t.Errorf("%d presets, %d brews", presets, r.m.Starts())
		}

		p := a.begin("set_dial_presets", args{"a": "three"})
		for before := presets; before == presets && p.running(); {
			r.clock.Advance(10 * time.Millisecond)
			before = 0
			for _, c := range r.codes(0) {
				if c == cmdPreset {
					before++
				}
			}
		}
		r.m.DropLink()
		r.wantIn(p.fails("")[0], "write all three again")
		if got := states(); got[0] != "A stale one edited" {
			t.Errorf("dials = %q", got)
		}
	})
}

func TestStatusOfEachState(t *testing.T) {
	idle := link.Status{Link: link.Connected, Machine: protocol.Event{State: protocol.Idle}}
	in := func(s protocol.State, code int) look {
		return look{allowed: true, link: link.Status{Link: link.Connected, Machine: protocol.Event{State: s, ErrorCode: code}}}
	}
	brew := core.Activity{Kind: core.KindBrew, Started: began}
	for name, c := range map[string]struct {
		x     look
		state string
		says  string // "" if a brew can start
	}{
		"idle":              {in(protocol.Idle, 0), "idle", ""},
		"auto":              {in(protocol.AutoSelector, 0), "idle", ""},
		"unknown":           {in(protocol.Unknown, 0), "unknown", "hasn't said"},
		"a new state":       {in(protocol.State(99), 0), "unknown", "hasn't said"},
		"armed":             {in(protocol.Armed, 0), "recipe loaded", "A recipe is loaded"},
		"loading":           {in(protocol.Loading, 0), "loading a recipe", "being loaded"},
		"confirm":           {in(protocol.AwaitingConfirm, 0), "about to brew", "about to brew"},
		"brewing":           {in(protocol.Brewing, 0), "brewing", "is brewing"},
		"paused":            {in(protocol.Paused, 0), "paused", "paused"},
		"done":              {in(protocol.Done, 0), "coffee ready", "lifted"},
		"no water":          {in(protocol.Error, 0x0C), "problem", "out of water"},
		"no beans":          {in(protocol.Error, 0x0F), "problem", "out of beans"},
		"problem":           {in(protocol.Error, 1), "problem", "reports a problem"},
		"saving":            {in(protocol.SavingPresets, 0), "saving the dials", "saving the dials"},
		"saved":             {in(protocol.PresetsSaved, 0), "dials saved", "just saved"},
		"connecting":        {look{allowed: true}, "unknown", "Not connected"},
		"off":               {look{allowed: true, link: link.Status{Link: link.MachineOff}}, "unknown", "off or asleep"},
		"released":          {look{allowed: true, released: true, link: link.Status{Link: link.Released}}, "unknown", "Only the owner can take it back"},
		"releasing":         {look{allowed: true, released: true, link: link.Status{Link: link.Releasing}}, "unknown", "no tool"},
		"taken back":        {look{allowed: true, link: link.Status{Link: link.Released}}, "unknown", "being taken back"},
		"agents off":        {look{link: idle}, "idle", "Only the owner can switch it on"},
		"being started":     {look{allowed: true, starting: true, link: idle}, "idle", "being started"},
		"loaded by a brew":  {look{allowed: true, activity: brew, loaded: true, link: idle}, "idle", "being started"},
		"in doubt":          {look{allowed: true, activity: brew, link: idle}, "idle", "may still be brewing"},
		"may be loaded":     {look{allowed: true, loaded: true, link: idle}, "idle", "may still be loaded"},
		"dials are written": {look{allowed: true, activity: core.Activity{Kind: core.KindDial}, link: idle}, "idle", "written to the dials"},
	} {
		got := c.x.view()
		if got.MachineState != c.state || got.CanStartBrew != (c.says == "") || got.Link == "" {
			t.Errorf("%s: %+v", name, got)
		}
		t.Run(name, func(t *testing.T) { (&rig{T: t}).wantIn(got.Message, c.says) })
	}
	x := look{allowed: true, link: idle}
	x.link.StateInferred = true
	if got := x.view(); !got.StateInferred || !got.CanStartBrew || got.Message == (look{allowed: true, link: idle}).view().Message {
		t.Errorf("inferred: %+v", got)
	}
}

// The status foretells what the core does.
func TestStatusAgreesWithTheCore(t *testing.T) {
	for name, set := range map[string]func(r *rig){
		"ready":     func(*rig) {},
		"armed":     func(r *rig) { r.setState(0x1F) },
		"done":      func(r *rig) { r.setState(0x24) },
		"brewing":   func(r *rig) { r.setState(0x10) },
		"no water":  func(r *rig) { r.setState(0x0C) },
		"saved":     func(r *rig) { r.setState(0x25) },
		"off":       func(r *rig) { r.m.PowerOff(); r.clock.Advance(time.Minute) },
		"released":  func(r *rig) { must(r.T, r.svc.Release()); synctest.Wait() },
		"forbidden": func(r *rig) { r.allow(false) },
		"left loaded": func(r *rig) {
			r.m.DropAfter(4)
			token, err := r.svc.BrewToken("two")
			must(r.T, err)
			done := make(chan struct{})
			go func() { err = r.svc.Brew(r.Context(), "two", token, true, "owner"); close(done) }()
			r.until(done)
			if !errors.Is(err, core.ErrLinkLost) && !errors.Is(err, core.ErrMayBeBrewing) {
				r.Fatalf("err = %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				set(r)
				st := a.status()
				p := a.begin("start_brew", r.brewArgs("one")).wait()
				if st.CanStartBrew == p.result.IsError {
					t.Errorf("status said %q, start_brew %q", st.Message, p.texts())
				}
				if name == "released" {
					r.wantIn(p.texts()[1], "Only the owner")
				}
			})
		})
	}
}

func TestStatusBeforeTheMachineIsReached(t *testing.T) {
	offline(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		if st := a.status(); st.CanStartBrew || st.Link != "connecting" || st.LastActivity != nil || st.MachineState != "unknown" {
			t.Errorf("status = %+v", st)
		}
	})
}
