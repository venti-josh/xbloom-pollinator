package mcp

import (
	"errors"
	"slices"
	"strings"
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
			r.wantIn(a.call("start_brew", in).fails(core.ErrRecipeChanged.Message)[1], "get_recipe", usedUp)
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
		b.call("start_brew", r.brewArgs("two")).fails("")
		b.status()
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

func TestABrewAtTheMachineDuringAStart(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		p := a.begin("start_brew", r.brewArgs("one"))
		r.clock.Advance(time.Second)
		r.setState(0x22)
		p.fails("Somebody started a brew at the machine, so this one was not started.")
		r.wantBrews(0)
		if st := a.status(); st.CanStartBrew || st.MachineState != "brewing" || st.LastActivity.Outcome != "refused" {
			t.Errorf("status = %+v, %+v", st, st.LastActivity)
		}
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
				r.wantIn(texts[1], "This was not tried again", "machine_status", usedUp)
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
	rested := func(s, from protocol.State) look {
		x := in(s, 0)
		x.link.RestedFrom = from
		return x
	}
	brew := core.Activity{Kind: core.KindBrew, Started: began}
	doubt, lost := brew, brew
	doubt.Detail = "The machine may still be brewing."
	lost.Outcome, lost.Ended = core.LinkLost, began.Add(time.Minute)
	noted := link.Status{Link: link.MachineOff, Note: link.NoteBrew}
	for name, c := range map[string]struct {
		x     look
		state string
		says  string // "" if a brew can start
	}{
		"idle":              {in(protocol.Idle, 0), "idle", ""},
		"auto":              {in(protocol.AutoSelector, 0), "idle", ""},
		"resting":           {rested(protocol.Resting, protocol.Idle), "idle", ""},
		"asleep":            {rested(protocol.Asleep, protocol.Done), "asleep", ""},
		"rested armed":      {rested(protocol.Resting, protocol.Armed), "unknown", "hasn't said"},
		"asleep, no beans":  {rested(protocol.Asleep, protocol.Error), "unknown", "hasn't said"},
		"rested, brewing":   {rested(protocol.Resting, protocol.Brewing), "unknown", "hasn't said"},
		"rested, no report": {in(protocol.Resting, 0), "unknown", "hasn't said"},
		"asleep, loaded":    {look{allowed: true, loaded: true, link: link.Status{Link: link.Connected, RestedFrom: protocol.Idle, Machine: protocol.Event{State: protocol.Asleep}}}, "asleep", "may still be loaded"},
		"unknown":           {in(protocol.Unknown, 0), "unknown", "hasn't said"},
		"a new state":       {in(protocol.State(99), 0), "unknown", "hasn't said"},
		"armed":             {in(protocol.Armed, 0), "recipe loaded", "A recipe is loaded"},
		"loading":           {in(protocol.Loading, 0), "loading a recipe", "being loaded"},
		"confirm":           {in(protocol.AwaitingConfirm, 0), "about to brew", "about to brew"},
		"brewing":           {in(protocol.Brewing, 0), "brewing", "is brewing"},
		"paused":            {in(protocol.Paused, 0), "paused", "paused"},
		"done":              {in(protocol.Done, 0), "coffee ready", "lift the cup"},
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
		"in doubt":          {look{allowed: true, activity: doubt, link: idle}, "idle", "may still be brewing"},
		"just begun":        {look{allowed: true, activity: brew, link: idle}, "idle", "being started"},
		"may be loaded":     {look{allowed: true, loaded: true, link: idle}, "idle", "may still be loaded"},
		"may be pouring":    {look{allowed: true, pouring: true, activity: lost, link: idle}, "idle", "so it may still be pouring. cancel_brew stops it"},
		"pouring, silent":   {look{allowed: true, pouring: true, activity: lost, link: link.Status{Link: link.Connected}}, "unknown", "so it may still be pouring"},
		"brews on":          {look{allowed: true, pouring: true, activity: lost, link: link.Status{Link: link.Connected, Machine: protocol.Event{State: protocol.Brewing}}}, "brewing", "is brewing"},
		"back a day later":  {look{allowed: true, pouring: true, now: began.Add(24 * time.Hour), lost: began, activity: lost, link: idle}, "idle", "rest for half a minute"},
		"armed, was lost":   {look{allowed: true, pouring: true, activity: lost, link: link.Status{Link: link.Connected, Machine: protocol.Event{State: protocol.Armed}}}, "recipe loaded", "A recipe is loaded"},
		"loads, was lost":   {look{allowed: true, pouring: true, activity: lost, link: link.Status{Link: link.Connected, Machine: protocol.Event{State: protocol.Loading}}}, "loading a recipe", "A recipe is being loaded"},
		"dials are written": {look{allowed: true, activity: core.Activity{Kind: core.KindDial}, link: idle}, "idle", "written to the dials"},
	} {
		got := c.x.view()
		if got.MachineState != c.state || got.CanStartBrew != (c.says == "") || got.Link == "" {
			t.Errorf("%s: %+v", name, got)
		}
		t.Run(name, func(t *testing.T) { (&rig{T: t}).wantIn(got.Message, c.says) })
	}
	if got := rested(protocol.Asleep, protocol.Idle).view().Message; !strings.HasPrefix(got, "A brew can start now, once the person has confirmed") || !strings.Contains(got, "wakes when a brew starts") {
		t.Errorf("asleep: %q", got)
	}
	// A lost brew is over after a while, but not a recipe that may be loaded.
	off := link.Status{Link: link.MachineOff}
	hand := core.Activity{Kind: core.KindDial, Outcome: core.Done, Ended: began}
	for name, c := range map[string]struct {
		x     look
		warns bool
	}{
		"just before":              {look{activity: lost, pouring: true, lost: lost.Ended, link: off, now: lost.Ended.Add(lostFor - time.Second)}, true},
		"just after":               {look{activity: lost, pouring: true, lost: lost.Ended, link: off, now: lost.Ended.Add(lostFor)}, false},
		"after, noted by the link": {look{activity: lost, pouring: true, lost: lost.Ended, link: noted, now: lost.Ended.Add(24 * time.Hour)}, false},
		"after, may be loaded":     {look{activity: lost, loaded: true, link: off, now: lost.Ended.Add(24 * time.Hour)}, true},
		"the clock was set back":   {look{activity: lost, pouring: true, lost: lost.Ended, link: off, now: lost.Ended.Add(-24 * time.Hour)}, true},
		"at the machine":           {look{activity: hand, pouring: true, lost: began.Add(time.Hour), link: noted, now: began.Add(time.Hour)}, true},
		"it has ended":             {look{activity: lost, link: off, now: lost.Ended}, false},
	} {
		if got := c.x.view().Message; strings.HasPrefix(got, "The link to the machine was lost") != c.warns {
			t.Errorf("%s: %q", name, got)
		}
	}
	// A brew that may be going on is what the message says first.
	for name, x := range map[string]look{
		"lost, off":                 {allowed: true, activity: lost, pouring: true, link: link.Status{Link: link.MachineOff}},
		"lost, connecting":          {allowed: true, activity: lost, pouring: true},
		"lost, agents off":          {activity: lost, pouring: true},
		"lost, released":            {allowed: true, activity: lost, pouring: true, released: true, link: link.Status{Link: link.Released}},
		"loaded, off":               {allowed: true, loaded: true, link: link.Status{Link: link.MachineOff}},
		"loaded, connecting":        {allowed: true, loaded: true},
		"begun at the machine, off": {allowed: true, pouring: true, link: noted},
	} {
		if got := x.view().Message; !strings.HasPrefix(got, "The link to the machine was lost during a brew, which may still be running or about to start: the person has to look at the machine now.") {
			t.Errorf("%s: %q", name, got)
		}
	}
	forbidden := in(protocol.Brewing, 0)
	forbidden.allowed = false
	if got := forbidden.view().Message; !strings.HasPrefix(got, "A brew can't start now. The machine is brewing. ") || !strings.Contains(got, "switched off") {
		t.Errorf("brewing with agents off: %q", got)
	}
	if got := in(protocol.Done, 0).view().Message; !strings.Contains(got, "ask the person again") || !strings.Contains(got, "empty cup") {
		t.Errorf("done: %q", got)
	}
	if got := (look{allowed: true, activity: brew, link: idle}).view().Message; strings.Contains(got, "cancel_brew") {
		t.Errorf("just begun: %q", got)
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
		"resting":   func(r *rig) { r.m.Rest(); synctest.Wait() },
		"asleep":    func(r *rig) { r.m.Sleep(); synctest.Wait() },
		"armed":     func(r *rig) { r.setState(0x1F) },
		"done":      func(r *rig) { r.setState(0x24) },
		"brewing":   func(r *rig) { r.setState(0x10) },
		"no water":  func(r *rig) { r.setState(0x0C) },
		"saved":     func(r *rig) { r.setState(0x25) },
		"off":       func(r *rig) { r.m.PowerOff(); r.clock.Advance(time.Minute) },
		"released":  func(r *rig) { must(r.T, r.svc.Release()); synctest.Wait() },
		"forbidden": func(r *rig) { r.allow(false) },
		"may be pouring": func(r *rig) {
			r.setState(0x22)
			r.m.DropLink()
			r.m.SetState(0x41)
			r.clock.Advance(3 * time.Second)
		},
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

// A cancel that comes while start_brew still reads the recipe, when the core
// knows of no brew yet, stops it all the same, whoever sent it.
func TestCancelBeforeTheCoreKnows(t *testing.T) {
	for _, stage := range []string{"reading", "read"} {
		for _, who := range []string{"the same session", "another agent"} {
			t.Run(stage+", "+who, func(t *testing.T) {
				kitchen(t, func(r *rig) {
					a, b := r.agent("claude"), r.agent("other")
					defer a.Close()
					defer b.Close()
					if who == "the same session" {
						b = a
					}
					release := make(chan struct{})
					r.s.hold = func(at string) {
						if at == stage {
							<-release
						}
					}
					p := a.begin("start_brew", r.brewArgs("one"))
					if !p.running() {
						t.Fatal("start_brew has returned")
					}
					b.begin("cancel_brew", nil).ok(nil)
					close(release)
					r.wantIn(p.fails(core.ErrCancelled.Message)[1], usedUp)
					r.clock.Advance(time.Minute)
					if sent := r.codes(0); slices.Contains(sent, cmdCommit) || slices.Contains(sent, cmdStart) || slices.Contains(sent, cmdGrinder) {
						t.Errorf("sent %#04x", sent)
					}
					r.wantBrews(0)
					r.s.hold = func(string) {}
					a.call("start_brew", r.brewArgs("one")).ok(nil) // a new one is not stopped
					r.wantBrews(1)
				})
			})
		}
	}
}

// Nor can one slip in while a cancel is waiting for the machine.
func TestStartDuringACancel(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		release := make(chan struct{})
		r.s.hold = func(at string) {
			if at == "read" {
				<-release
			}
		}
		stop := a.begin("cancel_brew", nil)
		if !stop.running() {
			t.Fatal("cancel_brew has returned")
		}
		p := a.begin("start_brew", r.brewArgs("one"))
		r.until(stop.done)
		r.m.Set(func(b *fakemachine.Behavior) { b.Mute = false })
		close(release)
		p.fails("A brew is being cancelled. Try again in a few seconds.")
		r.wantBrews(0)
	})
}

// Whatever refuses a start, the person has to be asked again: a sentence such as
// "Lift the cup first" must not become a call on the old confirmation.
func TestEveryRefusalUsesUpTheConfirmation(t *testing.T) {
	for name, set := range map[string]func(r *rig, in args){
		"done":            func(r *rig, _ args) { r.setState(0x24) },
		"brewing":         func(r *rig, _ args) { r.setState(0x10) },
		"dials saved":     func(r *rig, _ args) { r.setState(0x25) },
		"no water":        func(r *rig, _ args) { r.setState(0x0C) },
		"off":             func(r *rig, _ args) { r.m.PowerOff(); r.clock.Advance(time.Minute) },
		"released":        func(r *rig, _ args) { must(r.T, r.svc.Release()); synctest.Wait() },
		"agents off":      func(r *rig, _ args) { r.allow(false) },
		"changed":         func(_ *rig, in args) { in["revision"] = "old" },
		"no recipe":       func(_ *rig, in args) { in["recipe_id"] = "none" },
		"another start":   func(r *rig, _ args) { r.s.mu.Lock(); r.s.starting = true; r.s.mu.Unlock() },
		"refused to brew": func(r *rig, _ args) { r.m.Set(func(b *fakemachine.Behavior) { b.NoWater = true }) },
		"commit is lost":  func(r *rig, _ args) { r.m.Set(func(b *fakemachine.Behavior) { b.SwallowCommit = true }) },
	} {
		t.Run(name, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				a := r.agent("claude")
				defer a.Close()
				in := r.brewArgs("one")
				set(r, in)
				texts := a.call("start_brew", in).fails("")
				if len(texts) < 2 || !strings.HasSuffix(texts[1], usedUp) {
					t.Errorf("texts = %q", texts)
				}
				if r.m.Starts() != 0 {
					t.Errorf("%d brews", r.m.Starts())
				}
			})
		})
	}
	kitchen(t, func(r *rig) {
		a := r.stranger("claude")
		defer a.Close()
		if texts := a.call("start_brew", r.brewArgs("one")).fails(""); !strings.HasSuffix(texts[1], usedUp) {
			t.Errorf("texts = %q", texts)
		}
	})
}

// After the service starts nobody knows what was asked for before.
func TestLookBeforeTheFirstStart(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.stranger("claude")
		defer a.Close()
		r.silent(func() { r.wantIn(a.call("start_brew", r.brewArgs("one")).fails("")[1], "machine_status") })
		a.status()
		a.call("start_brew", r.brewArgs("one")).ok(nil)
		r.wantBrews(1)
	})
}

// Whoever loses the link in a brew is told first that it may be going on.
func TestStatusAfterALostLink(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("claude")
		defer a.Close()
		a.call("start_brew", r.brewArgs("one")).ok(nil)
		r.m.PowerOff()
		for _, after := range []time.Duration{0, time.Minute} {
			r.clock.Advance(after)
			st := a.status()
			if !strings.HasPrefix(st.Message, "The link to the machine was lost during a brew") || st.CanStartBrew {
				t.Errorf("%s: %q", st.Link, st.Message)
			}
		}
		// It is not said for ever.
		r.clock.Advance(24 * time.Hour)
		if st := a.status(); !strings.HasPrefix(st.Message, "A brew can't start now.") {
			t.Errorf("a day later: %q", st.Message)
		}
		// The machine is used again, and switched off a day later.
		r.m.PowerOn()
		r.clock.Advance(2 * time.Minute)
		if st := a.status(); !st.CanStartBrew || st.MayBePouring || st.Note != "" {
			t.Errorf("on again: %+v", st)
		}
		r.m.PowerOff()
		r.clock.Advance(lostFor)
		if st := a.status(); st.Link != "off" || !strings.HasPrefix(st.Message, "A brew can't start now.") || st.LastActivity.Outcome != "link lost" {
			t.Errorf("%s: %q, %+v", st.Link, st.Message, st.LastActivity)
		}
	})
}

func TestLooksAreBounded(t *testing.T) {
	s := &server{looked: map[string]bool{}}
	last := caller{}
	for i := range 3 * maxLooks {
		last = caller{name: string(rune('a' + i)), session: string(rune('a' + i))}
		s.look(last)
	}
	if len(s.looked) != maxLooks || !s.looked[last.keys()[1]] {
		t.Errorf("%d looks", len(s.looked))
	}
}
