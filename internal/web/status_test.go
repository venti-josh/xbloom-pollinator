package web

import (
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func TestStatusWords(t *testing.T) {
	now := time.Date(2026, 5, 4, 14, 0, 0, 0, time.Local)
	at := func(l link.LinkState, m protocol.State) link.Status {
		return link.Status{Link: l, Machine: protocol.Event{State: m}, Since: now.Add(-time.Minute)}
	}
	with := func(st link.Status, change func(*link.Status)) link.Status { change(&st); return st }
	rested := func(s *link.Status) { s.RestedFrom = protocol.AutoSelector }
	ended := func(o core.Outcome, ago time.Duration) core.Activity {
		return core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "owner", Started: now.Add(-ago - time.Minute), Ended: now.Add(-ago), Outcome: o, Detail: "Why."}
	}
	// Where a brew can be confirmed, and where it is offered.
	offers := map[string]string{
		"inferred": "ready free", "link lost and back at rest": "ready free", "old news": "ready free", "done, cup lifted": "ready free",
		"resting": "ready free", "asleep": "ready free", "done": "free", "bluetooth is stuck": "free", "released yesterday without an end": "free", "the machine is not let go of": "free",
	}
	for name, c := range map[string]struct {
		x    snapshot
		want Status
	}{
		"bluetooth is stuck": {
			snapshot{link: with(at(link.Connecting, protocol.Unknown), func(s *link.Status) { s.Link, s.Note = link.MachineOff, link.NoteStuck })},
			Status{Headline: "Bluetooth is stuck", Detail: "The Pi is starting it again. This takes a minute."},
		},
		"the machine is not let go of": {
			snapshot{link: with(at(link.Releasing, protocol.Unknown), func(s *link.Status) { s.Note = link.NoteHeld }), released: true, since: now},
			Status{Headline: "Letting go of the machine…", Note: link.NoteHeld + ".", Acquire: "Take it back"},
		},
		"released yesterday without an end": {
			snapshot{link: at(link.Released, protocol.Unknown), released: true, since: now.Add(-20 * time.Hour)},
			Status{Headline: "The xBloom app has it", Detail: "Since 3 May, 18:00, until you take it back.", Acquire: "Take it back"},
		},
		"nothing said": {
			snapshot{link: at(link.Connected, protocol.Unknown)},
			Status{Line: "Connected", Headline: "Not sure what the machine is doing", Detail: "It hasn’t said. Look at the machine.", Cancel: true, Release: true},
		},
		"inferred": {
			snapshot{link: with(at(link.Connected, protocol.Idle), func(s *link.Status) { s.StateInferred = true })},
			Status{Line: "Connected", Headline: "Probably ready to brew", Detail: "The machine hasn’t said so itself. Look at it to be sure.", Inferred: true, Cancel: true, Release: true},
		},
		"resting": {
			snapshot{link: with(at(link.Connected, protocol.Resting), rested)},
			Status{Line: "Connected", Headline: "Ready to brew", Release: true},
		},
		"asleep": {
			snapshot{link: with(at(link.Connected, protocol.Asleep), rested), activity: ended(core.Done, time.Second)},
			Status{Line: "Connected", Headline: "Asleep", Detail: "It wakes when you brew.", Release: true},
		},
		"asleep, and may be loaded": {
			snapshot{link: with(at(link.Connected, protocol.Asleep), rested), activity: ended(core.Unknown, 2*time.Hour), loaded: true},
			Status{Line: "Connected", Headline: "A recipe may be loaded", Detail: "It could still start. Cancel it, or stop it at the machine.", Name: "V60", Cancel: true},
		},
		"woken for a brew": {
			snapshot{link: with(at(link.Connected, protocol.Asleep), rested), starting: true},
			Status{Line: "Connected", Headline: "Starting the brew", Detail: "This can take up to 40 seconds.", Cancel: true},
		},
		"brewed by an agent": {
			snapshot{link: at(link.Connected, protocol.Brewing), activity: core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "agent:helper", Started: now.Add(-time.Minute)}},
			Status{Line: "Connected", Headline: "Brewing", Brew: "V60 · started by helper (agent) at 13:59", Cancel: true},
		},
		"brewed at the machine": {
			snapshot{link: at(link.Connected, protocol.Brewing)},
			Status{Line: "Connected", Headline: "Brewing", Cancel: true},
		},
		"link lost, brewed at the machine": {
			snapshot{link: with(at(link.Connecting, protocol.Unknown), func(s *link.Status) { s.Note = link.NoteBrew })},
			Status{Headline: "Connecting…", Note: "Link lost during brew. It may still be running: check the machine.", Cancel: true, Release: true},
		},
		"link lost and back at rest": {
			snapshot{link: with(at(link.Connected, protocol.Idle), func(s *link.Status) { s.Note = link.NoteBrew }), activity: ended(core.LinkLost, time.Minute)},
			Status{Line: "Connected", Headline: "Ready to brew", Brew: "V60 · link lost at 13:59", Outcome: "The machine is at rest again. How the brew ended isn’t known.", Release: true},
		},
		"old news": {
			snapshot{link: at(link.Connected, protocol.Idle), activity: ended(core.Refused, time.Hour)},
			Status{Line: "Connected", Headline: "Ready to brew", Release: true},
		},
		"done": {
			snapshot{link: at(link.Connected, protocol.Done), activity: ended(core.Done, time.Second)},
			Status{Line: "Connected", Headline: "Coffee is ready", Detail: "Lift the cup to brew another.", Brew: "V60", Release: true},
		},
		"done, cup lifted": {
			snapshot{link: at(link.Connected, protocol.Idle), activity: ended(core.Done, time.Second)},
			Status{Line: "Connected", Headline: "Ready to brew", Release: true},
		},
		"rests too soon": {
			snapshot{link: at(link.Connected, protocol.AutoSelector), activity: core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "owner", Started: now.Add(-time.Minute), Detail: "Wait."}},
			Status{Line: "Connected", Headline: "Not sure the brew has ended", Brew: "V60 · started by you at 13:59", Outcome: "Wait.", Cancel: true},
		},
		"may be loaded, and last said that it rests": {
			snapshot{link: at(link.Connected, protocol.AutoSelector), activity: ended(core.Unknown, 2*time.Hour), loaded: true},
			Status{Line: "Connected", Headline: "A recipe may be loaded", Detail: "It could still start. Cancel it, or stop it at the machine.", Name: "V60", Cancel: true},
		},
		"may be loaded, and the brew has just failed": {
			snapshot{link: at(link.Connected, protocol.AutoSelector), activity: ended(core.Refused, time.Minute), loaded: true},
			Status{Line: "Connected", Headline: "A recipe may be loaded", Detail: "It could still start. Cancel it, or stop it at the machine.", Brew: "V60 · refused at 13:59", Cancel: true},
		},
		"may be loaded after a cancel": {
			snapshot{link: at(link.Connected, protocol.AutoSelector), activity: ended(core.Refused, time.Minute), loaded: true, uncancelled: true},
			Status{Line: "Connected", Headline: "A recipe may be loaded", Detail: "The machine didn’t confirm the cancel, so it could still brew. Cancel again, or stop it at the machine.", Brew: "V60 · refused at 13:59", Cancel: true},
		},
		"may be loaded, and out of water": {
			snapshot{link: with(at(link.Connected, protocol.Error), func(s *link.Status) { s.Machine.ErrorCode = 0x0C }), activity: ended(core.Refused, time.Minute), loaded: true},
			Status{Line: "Connected", Headline: "Out of water", Brew: "V60 · refused at 13:59", Name: "V60", Outcome: "Why.", Cancel: true},
		},
		"may be loaded, and not connected": {
			snapshot{link: at(link.MachineOff, protocol.Unknown), activity: ended(core.LinkLost, 2*time.Hour), loaded: true},
			Status{Headline: "Machine off or asleep", Detail: "A recipe may be loaded, and could still start. Look at the machine.", Name: "V60", Cancel: true, Release: true, Acquire: "Try now"},
		},
		"weights of a brew": {
			snapshot{link: with(at(link.Connected, protocol.Brewing), func(s *link.Status) { s.Machine.WaterG, s.Machine.CoffeeG = 42.4, 11.6 }), activity: core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "owner", Started: now}, total: 240},
			Status{Line: "Connected", Headline: "Brewing", Brew: "V60 · started by you at 14:00", Name: "V60", Weights: "Water 42 of 240 g · Cup 12 g", Cancel: true},
		},
		"weights of a brew begun at the machine": {
			snapshot{link: with(at(link.Connected, protocol.Brewing), func(s *link.Status) { s.Machine.WaterG = 42 }), activity: ended(core.Done, time.Minute), total: 240},
			Status{Line: "Connected", Headline: "Brewing", Weights: "Water 42 g · Cup 0 g", Cancel: true},
		},
		"the dials are being written": {
			snapshot{link: at(link.Connected, protocol.Idle), writing: true, activity: core.Activity{Kind: core.KindDial, Started: now}},
			Status{Line: "Connected", Headline: "Writing the dials", Detail: "This takes a few seconds. Leave the machine on.", Cancel: true},
		},
		"the dials are about to be written": {
			snapshot{link: at(link.Connected, protocol.Idle), writing: true, activity: ended(core.Done, time.Hour)},
			Status{Line: "Connected", Headline: "Preparing to write the dials", Detail: "Leave the machine on.", Cancel: true},
		},
		"being started": {
			snapshot{link: at(link.Connected, protocol.Armed), activity: core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "owner", Started: now}},
			Status{Line: "Connected", Headline: "Starting the brew", Detail: "This can take up to 40 seconds.", Brew: "V60 · started by you at 14:00", Cancel: true},
		},
		"cancelling": {
			snapshot{link: with(at(link.Connected, protocol.AutoSelector), func(s *link.Status) { s.Note = "Something else" }), cancelling: true, activity: core.Activity{Kind: core.KindBrew, RecipeName: "V60", Author: "owner", Started: now, Detail: "Wait."}},
			Status{Line: "Connected", Headline: "Cancelling…", Detail: "This can take 10 seconds.", Brew: "V60 · started by you at 14:00", Cancel: true},
		},
		"cancelled": {
			snapshot{link: at(link.Connected, protocol.AutoSelector), cancelled: true, cancelledName: "Small cup"},
			Status{Line: "Connected", Headline: "Ready to brew", State: "Cancelled", Name: "Small cup", Cancelled: "Cancelled · Small cup"},
		},
		"cancelled, and the machine brews": {
			snapshot{link: at(link.Connected, protocol.Brewing), cancelled: true, cancelledName: "Small cup"},
			Status{Line: "Connected", Headline: "Brewing", Cancel: true},
		},
	} {
		c.x.now = now
		got := c.x.view()
		c.want.Link, c.want.Machine, c.want.Tone = got.Link, got.Machine, got.Tone
		c.want.Ready, c.want.Free = strings.Contains(offers[name], "ready"), strings.Contains(offers[name], "free")
		if c.want.State == "" {
			c.want.State = c.want.Headline
		}
		if name := "V60"; strings.Contains(c.want.Brew, name) {
			c.want.Name = name
		}
		if got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, c.want)
		}
	}
}
