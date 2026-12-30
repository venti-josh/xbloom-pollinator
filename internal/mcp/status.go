package mcp

import (
	"context"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

type statusOut struct {
	Message      string `json:"message" jsonschema:"a brew that may be going on out of reach, then whether a brew can start now and, if not, why"`
	CanStartBrew bool   `json:"can_start_brew" jsonschema:"by an agent, once the person has confirmed an empty cup and the water"`

	Link          string `json:"link" jsonschema:"of the Bluetooth link to the machine: connecting, connected, off, released or releasing"`
	MachineState  string `json:"machine_state"`
	StateInferred bool   `json:"state_inferred"`

	RecipeMayBeLoaded bool          `json:"recipe_may_be_loaded"`
	MayBePouring      bool          `json:"may_be_pouring" jsonschema:"the link was lost during a brew, and nothing has shown since that it has ended"`
	LastActivity      *activityJSON `json:"last_activity,omitempty" jsonschema:"missing if there was none since the service started"`

	AgentsMayStart bool   `json:"agents_may_start" jsonschema:"the owner's setting"`
	Released       bool   `json:"released" jsonschema:"the machine is let go for the xBloom app"`
	ReleasedUntil  string `json:"released_until,omitempty"`

	Water   float64 `json:"water_g,omitempty" jsonschema:"poured so far, during a brew"`
	Cup     float64 `json:"cup_g,omitempty" jsonschema:"in the cup so far, during a brew"`
	Note    string  `json:"note,omitempty" jsonschema:"about the link"`
	Problem string  `json:"problem,omitempty" jsonschema:"with the service's saved settings"`
}

type activityJSON struct {
	Kind       string   `json:"kind" jsonschema:"brew or dial"`
	RecipeID   string   `json:"recipe_id,omitempty"`
	RecipeName string   `json:"recipe_name,omitempty"`
	Dials      []string `json:"dials,omitempty" jsonschema:"names of the recipes written to A, B and C"`
	By         string   `json:"by" jsonschema:"owner, or agent: and what the agent calls itself"`
	Started    string   `json:"started"`
	Ended      string   `json:"ended,omitempty"`
	Outcome    string   `json:"outcome" jsonschema:"running, done, cancelled, link lost, refused or unknown"`
	Detail     string   `json:"detail,omitempty"`
}

// look is what a status is made of.
type look struct {
	now      time.Time
	starting bool // a brew is being started, by whomever
	writing  bool // the dials are being written, or the machine woken for that
	activity core.Activity
	loaded   bool
	pouring  bool      // the link was lost in a brew that may still be going on
	lost     time.Time // when
	link     link.Status
	allowed  bool
	until    time.Time
	released bool
}

func (s *server) machineStatus(_ context.Context, who caller, _ nothing) (statusOut, error) {
	// Before anything is read: what ends after this has not been seen.
	x := look{starting: s.look(who), now: s.now()}
	underway := s.svc.Underway()
	x.starting, x.writing = x.starting || underway == core.KindBrew, underway == core.KindDial
	x.activity, _ = s.svc.Activity()
	x.loaded = s.svc.MayBeLoaded() // after the activity, as the core says
	x.lost, x.pouring = s.svc.MayBePouring()
	x.link = s.owner.Status()
	x.allowed = s.svc.Settings().AgentStartEnabled
	_, x.until, x.released = s.svc.Released()
	out := x.view()
	if err := s.svc.Problem(); err != nil {
		out.Problem = err.Error()
	}
	return out, nil
}

var linkNames = map[link.LinkState]string{
	link.Connecting: "connecting", link.Connected: "connected", link.MachineOff: "off", link.Released: "released", link.Releasing: "releasing",
}

var stateNames = map[protocol.State]string{
	protocol.Unknown: "unknown", protocol.Idle: "idle", protocol.AutoSelector: "idle", protocol.Armed: "recipe loaded",
	protocol.Brewing: "brewing", protocol.Paused: "paused", protocol.Done: "coffee ready", protocol.Error: "problem",
	protocol.Loading: "loading a recipe", protocol.AwaitingConfirm: "about to brew", protocol.SavingPresets: "saving the dials",
	protocol.PresetsSaved: "dials saved", protocol.Resting: "idle", protocol.Asleep: "asleep",
}

func (x look) view() statusOut {
	x.link.Machine.State = x.link.Doing()
	m := x.link.Machine
	out := statusOut{
		Link: linkNames[x.link.Link], MachineState: stateNames[m.State], StateInferred: x.link.StateInferred,
		RecipeMayBeLoaded: x.loaded, MayBePouring: x.pouring, AgentsMayStart: x.allowed, Released: x.released, ReleasedUntil: when(x.until), Note: x.link.Note,
	}
	if x.link.Link != link.Connected || out.MachineState == "" {
		out.MachineState = "unknown"
	}
	if m.State == protocol.Brewing || m.State == protocol.Paused || m.State == protocol.Done {
		out.Water, out.Cup = m.WaterG, m.CoffeeG
	}
	if a := x.activity; a.Kind != "" {
		j := &activityJSON{Kind: string(a.Kind), RecipeID: a.RecipeID, RecipeName: a.RecipeName, By: a.Author, Started: when(a.Started), Ended: when(a.Ended), Outcome: string(a.Outcome), Detail: a.Detail}
		if a.Outcome == core.Running {
			j.Outcome = "running"
		}
		if a.Kind == core.KindDial {
			j.Dials = a.Slots[:]
		}
		out.LastActivity = j
	}
	why := x.whyNot()
	switch {
	case why != "":
		out.Message = "A brew can't start now. " + why
		if x.outOfReach() {
			out.Message = "The link to the machine was lost during a brew, which may still be running or about to start: the person has to look at the machine now. " + out.Message
		}
	case x.link.StateInferred:
		out.CanStartBrew = true
		out.Message = "A brew can probably start now, but the machine hasn't said itself that it is at rest: ask the person to look at it, and to confirm that an empty cup is under the dripper and water is in the tank."
	default:
		out.CanStartBrew = true
		out.Message = "A brew can start now, once the person has confirmed that an empty cup is under the dripper and water is in the tank."
		if m.State == protocol.Asleep {
			out.Message += " The machine is asleep, and wakes when a brew starts."
		}
	}
	return out
}

// lostFor is how long a brew that lost its link is taken to be possibly running.
// None takes nearly as long.
const lostFor = 30 * time.Minute

// outOfReach reports whether the link is down and the machine may be pouring
// unseen: after a brew that lost the link, whoever began it, or with a recipe
// loaded. The core ends that doubt when the machine is back and reports that it
// is done or rests.
func (x look) outOfReach() bool {
	if x.link.Link == link.Connected {
		return false
	}
	return x.loaded || x.pouring && x.lately()
}

// lately reports whether the link was lost so recently that the machine can still
// be pouring. Both times are of this process and carry the monotonic clock, so it
// does not matter if the Pi's clock is set in between.
func (x look) lately() bool { return x.now.Sub(x.lost) < lostFor }

// whyNot says why an agent can't start a brew, or "". The core decides when one
// is started; this foretells what it will say. What the machine is doing comes
// before the owner's setting.
func (x look) whyNot() string {
	why := x.inTheWay()
	if !x.allowed {
		why = strings.TrimSpace(why + " Starting a brew from an agent is switched off. " + onlyTheOwner)
	}
	return why
}

// inTheWay is whyNot for what the machine is doing.
func (x look) inTheWay() string {
	a := x.activity
	running := a.Kind != "" && a.Outcome == core.Running
	switch {
	case x.released || x.link.Link == link.Releasing:
		return "The machine is released to the xBloom app. Only the owner can take it back, on the page; there is no tool for that."
	case x.writing || running && a.Kind == core.KindDial:
		return "Recipes are being written to the dials. Look again in a few seconds."
	}
	switch x.link.Link {
	case link.Connected:
	case link.Connecting:
		return "Not connected to the machine yet. Look again in a few seconds."
	case link.Released:
		return "The machine is being taken back from the xBloom app. Look again in a few seconds."
	default:
		return "The machine is off or asleep, or out of reach."
	}
	switch m := x.link.Machine; m.State {
	case protocol.Brewing:
		return "The machine is brewing."
	case protocol.Paused:
		return "The machine has paused in a brew."
	case protocol.Done:
		return "The coffee is ready. The person has to lift the cup and put an empty cup in its place; ask the person again about the cup and the water before you call start_brew."
	case protocol.AwaitingConfirm:
		return "The machine is about to brew."
	case protocol.Error:
		switch m.ErrorCode {
		case 0x0C:
			return "The machine is out of water. The person should look at its screen before refilling it: it may go on with the brew."
		case 0x0F:
			return "The machine is out of beans. The person should look at its screen before refilling them: it may go on with the brew."
		}
		return "The machine reports a problem. The person has to look at its screen."
	}
	// Right after it has begun, a brew has neither loaded anything nor a detail. One
	// in doubt has a detail.
	if x.starting || running && (x.loaded || a.Detail == "") {
		return "A brew is being started."
	}
	state := x.link.Machine.State
	if x.pouring && x.lately() && state != protocol.Armed && state != protocol.Loading {
		return "The link dropped while the machine was brewing, so it may still be pouring. cancel_brew stops it, or the person stops it at the machine."
	}
	switch state {
	case protocol.Idle, protocol.AutoSelector, protocol.Resting, protocol.Asleep: // a brew wakes it
	case protocol.Armed:
		return "A recipe is loaded, and brews if somebody presses the button on the machine. cancel_brew clears it."
	case protocol.Loading:
		return "A recipe is being loaded."
	case protocol.SavingPresets:
		return "The machine is saving the dials. If it shows RETRY, turning it off and on can help."
	case protocol.PresetsSaved:
		return "The machine has just saved the dials. Look again in a few seconds."
	default:
		return "The machine hasn't said what it is doing. The person has to look at it."
	}
	switch {
	case x.pouring:
		return "The link dropped during the last brew, so the machine has to rest for half a minute first. Look again then."
	case running:
		return "The machine says that it rests, but too soon for a finished brew: it may still be brewing. Wait half a minute, or call cancel_brew."
	case x.loaded && state == protocol.Asleep: // it may not answer a cancel
		return "The last recipe may still be loaded or about to start. cancel_brew clears it, but the machine is asleep: if that doesn't work, the person has to wake it first."
	case x.loaded:
		return "The last recipe may still be loaded or about to start. cancel_brew clears it."
	}
	return ""
}

// when is a time as an agent can read it, or "".
func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

type dialOut struct {
	Message string     `json:"message"`
	Stale   bool       `json:"stale" jsonschema:"the last write was not confirmed: all three have to be written again"`
	Dials   []slotJSON `json:"dials"`
}

type slotJSON struct {
	Dial     string      `json:"dial" jsonschema:"A, B or C"`
	State    string      `json:"state" jsonschema:"known, unknown or stale"`
	RecipeID string      `json:"recipe_id,omitempty"`
	Recipe   *recipeJSON `json:"recipe,omitempty" jsonschema:"as it was written to the dial"`
	Written  string      `json:"written,omitempty"`
	Library  string      `json:"library,omitempty" jsonschema:"the saved recipe compared with this: same, edited, deleted or unreadable"`
}

func (s *server) getDial(context.Context, caller, nothing) (dialOut, error) { return s.dial(), nil }

func (s *server) dial() dialOut {
	d := s.svc.Dial()
	out := dialOut{Stale: d.Stale, Message: "This is what was last written to the dials from here."}
	unknown := false
	for i, slot := range d.Slots {
		j := slotJSON{Dial: core.Slot(i).String(), State: "unknown"}
		if slot.Known {
			j = slotJSON{j.Dial, "known", slot.RecipeID, toJSON(*slot.Snapshot), when(slot.WrittenAt), string(slot.Library)}
			if d.Stale {
				j.State = "stale"
			}
		}
		unknown = unknown || !slot.Known
		out.Dials = append(out.Dials, j)
	}
	switch {
	case d.Stale:
		out.Message = "The last write to the dials was not confirmed: they may hold these recipes, the newer ones or neither. All three have to be written again."
	case unknown:
		out.Message = "What is on some of the dials is unknown. The next set_dial_presets has to name a recipe for each of those."
	}
	return out
}
