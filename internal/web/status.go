package web

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// recent is how long what went wrong is shown, and how long a brew whose end is
// not known is taken to be possibly running. None takes nearly as long.
const recent = 30 * time.Minute

// afterCancel is how long a cancel that was confirmed is shown for.
const afterCancel = 5 * time.Second

// Status is what the page says about the machine, in words for the person making
// coffee. An empty text is not shown.
type Status struct {
	Link     string `json:"link"`    // of link.LinkState
	Machine  string `json:"machine"` // what it is doing, for programs
	Inferred bool   `json:"inferred"`

	Tone     string `json:"tone"` // ok, busy, off or bad
	Line     string `json:"line"` // the link, if the headline is about the machine
	Headline string `json:"headline"`
	State    string `json:"state"` // the headline, or for a while after a cancel that
	Detail   string `json:"detail"`
	Brew     string `json:"brew"`    // which one, and who started it
	Name     string `json:"name"`    // of the recipe that Cancel is about, if it is ours
	Outcome  string `json:"outcome"` // what is to be known about its end
	Weights  string `json:"weights"`
	Note     string `json:"note"`

	// Cancelled is said in Cancel's place for afterCancel, and nothing is offered
	// meanwhile that a hurried second tap could hit.
	Cancelled string `json:"cancelled"`

	Cancel  bool   `json:"cancel"`  // something could be loaded, brewing or unknown
	Ready   bool   `json:"ready"`   // a brew can be confirmed now
	Free    bool   `json:"free"`    // nothing is in the way of offering one
	Release bool   `json:"release"` // the app can be let in
	Acquire string `json:"acquire"` // what the button says
	Record  bool   `json:"record"`  // the brew that runs is being recorded
	Dial    string `json:"dial"`    // changes when the dials were written
}

// snapshot is what a Status is made of.
type snapshot struct {
	now      time.Time
	link     link.Status
	activity core.Activity // Kind is empty if there was none
	since    time.Time     // of a release
	until    time.Time
	released bool
	loaded   bool // see core.MayBeLoaded
	pouring  bool // see core.MayBePouring
	lost     time.Time
	total    int // the water of the activity's recipe in ml, 0 if not known
	// How the last Cancel from the page ended, while it is about this activity.
	uncancelled   bool // it was not confirmed
	cancelled     bool // it was, a moment ago
	cancelledName string
	// Calls that have not returned; of cancels, only those from the page. The core's
	// activity begins some seconds after a Brew or PutOnDial if the machine has to
	// wake.
	starting, writing, cancelling bool
	recording                     bool
}

func (s *server) look() snapshot {
	x := snapshot{now: s.now(), link: s.owner.Status(), starting: s.starting.Load() > 0, writing: s.writing.Load() > 0, cancelling: s.cancelling.Load() > 0}
	switch s.svc.Underway() { // also from an agent
	case core.KindBrew:
		x.starting = true
	case core.KindDial:
		x.writing = true
	}
	x.activity, _ = s.svc.Activity() // before MayBeLoaded, which says why
	x.loaded = s.svc.MayBeLoaded()
	x.lost, x.pouring = s.svc.MayBePouring()
	x.total = s.water.of(x.activity)
	s.lastCancel.show(&x)
	x.since, x.until, x.released = s.svc.Released()
	_, x.recording = s.log.Running()
	return x
}

// waterMemo is how much water a brew takes, as its recipe was when it was sent.
// That is only known of a brew from this page.
type waterMemo struct {
	mu   sync.Mutex
	brew time.Time // when it was started
	ml   int
}

func (m *waterMemo) set(a core.Activity, ml int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.brew, m.ml = a.Started, ml
}

func (m *waterMemo) of(a core.Activity) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a.Kind != core.KindBrew || !m.brew.Equal(a.Started) {
		return 0
	}
	return m.ml
}

// lastCancel is how the last Cancel from the page ended.
type lastCancel struct {
	mu        sync.Mutex
	at        time.Time // zero if there was none
	confirmed bool
	name      string    // of the recipe it was about, if it was ours
	about     time.Time // when the activity it found began
}

func (c *lastCancel) set(at time.Time, confirmed bool, name string, a core.Activity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.confirmed, c.name, c.about = at, confirmed, name, a.Started
}

// show puts it into x, unless something else has begun since.
func (c *lastCancel) show(x *snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || !c.about.Equal(x.activity.Started) {
		return
	}
	x.uncancelled = !c.confirmed
	x.cancelled = c.confirmed && x.now.Sub(c.at) < afterCancel
	x.cancelledName = c.name
}

var stateNames = map[protocol.State]string{
	protocol.Unknown: "unknown", protocol.Idle: "idle", protocol.AutoSelector: "auto selector", protocol.Armed: "armed",
	protocol.Brewing: "brewing", protocol.Paused: "paused", protocol.Done: "done", protocol.Error: "error",
	protocol.Loading: "loading", protocol.AwaitingConfirm: "awaiting confirm", protocol.SavingPresets: "saving presets",
	protocol.PresetsSaved: "presets saved", protocol.Resting: "resting", protocol.Asleep: "asleep",
}

func (x snapshot) view() Status {
	x.link.Machine.State = x.link.Doing()
	m := x.link.Machine
	v := Status{Record: x.recording, Link: x.link.Link.String(), Machine: stateNames[m.State], Inferred: x.link.StateInferred}
	connected := x.link.Link == link.Connected
	if connected {
		v.Line = "Connected"
		v.Headline, v.Detail, v.Tone = machineWords(m)
		if x.link.StateInferred && m.State != protocol.Unknown {
			first, n := utf8.DecodeRuneInString(v.Headline)
			v.Headline = "Probably " + string(unicode.ToLower(first)) + v.Headline[n:]
			v.Detail = "The machine hasn’t said so itself. Look at it to be sure."
		}
	} else {
		v.linkWords(x)
	}

	a := x.activity
	brew, running := a.Kind == core.KindBrew, a.Kind != "" && a.Outcome == core.Running
	ended := !running && a.Kind != "" && x.now.Sub(a.Ended) < recent
	atRest := connected && !x.link.StateInferred && harmless(m.State)
	lost := brew && ended && (a.Outcome == core.LinkLost || a.Outcome == core.Unknown)
	unwatched := x.link.Note == link.NoteBrew && x.now.Sub(x.link.Since) < recent
	sending := running && a.Kind == core.KindDial // it begins right before the first frame
	writing := x.writing || sending
	maybe := x.loaded && !running // the activity is over, and the recipe may not be
	lately := x.now.Sub(x.lost) < recent
	pouring := x.pouring && (connected || lately) // off for longer, it has stopped
	quiet := x.link.StateInferred || harmless(m.State) || m.State == protocol.Unknown

	said := x.cancelling || pouring && connected
	warning := "" // of a machine that is out of reach
	switch {
	case x.cancelling:
		v.Tone, v.Headline, v.Detail = "busy", "Cancelling…", "This can take 10 seconds."
	case sending:
		v.Tone, v.Headline, v.Detail = "busy", "Writing the dials", "This takes a few seconds. Leave the machine on."
	case writing:
		v.Tone, v.Headline, v.Detail = "busy", "Preparing to write the dials", "Leave the machine on."
	case brew && running && a.Detail != "": // it says that it rests, too soon to be believed
		v.Tone, v.Headline, v.Detail = "busy", "Not sure the brew has ended", ""
	case (x.starting || brew && running) && !(connected && (m.State == protocol.Brewing || m.State == protocol.Paused)):
		v.Tone, v.Headline, v.Detail = "busy", starting, startingDetail
	case pouring && connected && quiet && !lately:
		v.Tone, v.Headline, v.Detail = "busy", "Checking that the machine is at rest", "The link dropped during the last brew. This takes half a minute."
	case pouring && connected && quiet:
		v.Tone, v.Headline, v.Detail = "busy", "It may still be pouring", "The link dropped while it was brewing. Cancel, or stop it at the machine."
		if x.uncancelled {
			v.Detail = uncancelled
		}
	case pouring && !connected:
		warning = "The link dropped while it was brewing, so it may still be pouring. Stop it at the machine."
	case maybe && connected && quiet:
		// It said so before, or has not said anything since.
		v.Tone, v.Headline, v.Detail = "busy", "A recipe may be loaded", "It could still start. Cancel it, or stop it at the machine."
		if x.uncancelled || a.Detail == core.ErrCancelUnconfirmed.Message {
			v.Detail = uncancelled
		}
		said = true
	case maybe && !connected:
		warning = "A recipe may be loaded, and could still start. Look at the machine."
	}
	if warning != "" {
		said = true
		if x.released { // which has its own detail
			v.Note = warning
		} else {
			v.Detail = warning
		}
	}
	if brew {
		v.brewWords(x, running, ended, atRest && !maybe && !pouring)
	}
	if said { // all there is to know now
		v.Outcome = ""
	}
	if connected && (m.State == protocol.Brewing || m.State == protocol.Paused || m.State == protocol.Done) && m.WaterG >= 1 {
		of := ""
		if x.total > 0 && brew && (running || ended && a.Outcome == core.Done && m.State == protocol.Done) {
			of = fmt.Sprintf(" of %d", x.total)
		}
		v.Weights = fmt.Sprintf("Water %.0f%s g · Cup %.0f g", m.WaterG, of, m.CoffeeG)
	}
	switch x.link.Note {
	case link.NoteBrew:
		if !atRest && unwatched && !pouring && !(brew && a.Outcome == core.LinkLost) {
			v.Note = x.link.Note + ". It may still be running: check the machine."
		}
	case link.NotePresets:
		if !atRest {
			v.Note = x.link.Note + "."
		}
	case "", link.NoteStuck:
	default:
		v.Note = x.link.Note + "."
	}
	if x.cancelling {
		v.Note = ""
	}

	if connected {
		v.Cancel = !atRest
	} else {
		v.Cancel = lost || unwatched
	}
	// The core refuses it while the recipes for the dials are on their way, and says so.
	v.Cancel = v.Cancel || writing || x.starting || x.cancelling || brew && running || x.loaded || pouring
	if brew && (running || x.loaded || pouring && a.Outcome == core.LinkLost || v.Brew != "") {
		v.Name = a.RecipeName
	}
	switch {
	case x.released || x.link.Link == link.Released || x.link.Link == link.Releasing:
		v.Acquire = "Take it back"
	case x.link.Link == link.MachineOff && x.link.Note != link.NoteStuck:
		v.Acquire = "Try now"
	}
	idle := !running && !writing && !x.starting && !x.cancelling
	// Out of reach of Cancel, a machine in doubt can still be let go.
	v.Release = idle && !x.released && x.link.Note != link.NoteStuck && !(connected && (x.loaded || pouring || held(m.State)))
	idle = idle && !x.loaded && !pouring
	rests := false
	switch m.State {
	case protocol.Idle, protocol.AutoSelector, protocol.Resting, protocol.Asleep: // a brew wakes it
		rests = connected
	}
	v.Ready = idle && !x.released && rests // as the core sees it, also if that is only inferred
	v.Free = idle && (v.Ready || !v.Cancel)
	v.State = v.Headline
	if x.cancelled && !v.Cancel {
		v.State, v.Name, v.Cancelled = "Cancelled", x.cancelledName, "Cancelled"
		if v.Name != "" {
			v.Cancelled += " · " + v.Name
		}
		v.Ready, v.Free, v.Release = false, false, false
	}
	if a.Kind == core.KindDial && !running {
		v.Dial = a.Ended.UTC().Format(time.RFC3339Nano)
	}
	return v
}

// linkWords is for a machine that is not connected: nothing is known of it.
func (v *Status) linkWords(x snapshot) {
	v.Tone = "off"
	if x.link.Note == link.NoteStuck {
		v.Tone, v.Headline, v.Detail = "bad", "Bluetooth is stuck", "The Pi is starting it again. This takes a minute."
		return
	}
	switch x.link.Link {
	case link.Connecting:
		v.Headline, v.Tone = "Connecting…", "busy"
	case link.MachineOff:
		v.Headline, v.Detail = "Machine off or asleep", "Still trying to connect."
	case link.Released:
		if !x.released {
			v.Headline, v.Tone = "Taking the machine back…", "busy"
			return
		}
		v.Headline = "The xBloom app has it"
		v.Detail = "Since " + clock(x.since, x.now) + ", until you take it back."
		if !x.until.IsZero() {
			v.Detail = "Since " + clock(x.since, x.now) + ", until " + clock(x.until, x.now) + "."
		}
	case link.Releasing:
		v.Headline, v.Tone = "Letting go of the machine…", "busy"
	}
}

const uncancelled = "The machine didn’t confirm the cancel, so it could still brew. Cancel again, or stop it at the machine."

const starting, startingDetail = "Starting the brew", "This can take up to 40 seconds."

func (v *Status) brewWords(x snapshot, running, ended, atRest bool) {
	a := x.activity
	name := a.RecipeName
	switch {
	case running:
		v.Brew = name + " · started by " + who(a.Author) + " at " + clock(a.Started, x.now)
		v.Outcome = inWords(a.Detail)
	case !ended:
	case a.Outcome == core.Done:
		if x.link.Machine.State == protocol.Done {
			v.Brew = name
		}
	default:
		how := string(a.Outcome)
		if a.Outcome == core.Unknown {
			how = "not confirmed"
		}
		v.Brew = name + " · " + how + " at " + clock(a.Ended, x.now)
		switch {
		case a.Outcome == core.Refused && x.link.Machine.State == protocol.Error: // the same news, once
			v.Outcome, v.Detail = a.Detail, ""
		case a.Outcome == core.LinkLost && atRest:
			v.Outcome = "The machine is at rest again. How the brew ended isn’t known."
		default:
			v.Outcome = inWords(a.Detail)
		}
	}
}

// inWords is what the core says, in the page's words where those differ.
func inWords(text string) string {
	if text == core.ErrCancelUnconfirmed.Message {
		return uncancelled
	}
	return text
}

func machineWords(m protocol.Event) (headline, detail, tone string) {
	switch m.State {
	case protocol.Idle, protocol.AutoSelector, protocol.Resting:
		return "Ready to brew", "", "ok"
	case protocol.Asleep:
		return "Asleep", "It wakes when you brew.", "ok"
	case protocol.Armed:
		return "A recipe is loaded", "It brews if someone presses the button on the machine.", "busy"
	case protocol.Loading:
		return "Loading a recipe", "", "busy"
	case protocol.AwaitingConfirm:
		return "About to brew", "", "busy"
	case protocol.Brewing:
		return "Brewing", "", "busy"
	case protocol.Paused:
		return "Paused", "", "busy"
	case protocol.Done:
		return "Coffee is ready", "Lift the cup to brew another.", "ok"
	case protocol.SavingPresets:
		return "Saving the dials", "If the machine shows RETRY, try turning it off and on.", "busy"
	case protocol.PresetsSaved:
		return "The dials are saved", "", "ok"
	case protocol.Error:
		switch m.ErrorCode {
		case 0x0C:
			return "Out of water", "Look at its screen before you refill it: it may go on with the brew.", "bad"
		case 0x0F:
			return "Out of beans", "Look at its screen before you refill them: it may go on with the brew.", "bad"
		}
		return "The machine reports a problem", "Look at its screen.", "bad"
	}
	return "Not sure what the machine is doing", "It hasn’t said. Look at the machine.", "busy"
}

// harmless is a state in which nothing is loaded or brewing. Error is not one: a
// machine that ran out of water or beans may go on when it has some.
func harmless(s protocol.State) bool {
	switch s {
	case protocol.Idle, protocol.AutoSelector, protocol.Done, protocol.SavingPresets, protocol.PresetsSaved, protocol.Resting, protocol.Asleep:
		return true
	}
	return false
}

// held is a state in which the core does not let go of the machine.
func held(s protocol.State) bool {
	switch s {
	case protocol.Armed, protocol.Loading, protocol.AwaitingConfirm, protocol.Brewing, protocol.Paused:
		return true
	}
	return false
}

// who names an author to the owner.
func who(author string) string {
	if author == owner {
		return "you"
	}
	if name := strings.TrimPrefix(author, "agent:"); name != "" {
		return name + " (agent)"
	}
	return "an agent"
}

// clock is a time as a person says it, with the day if that is not today.
func clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	if t.Year() == now.Year() {
		return t.Format("2 Jan, 15:04")
	}
	return t.Format("2 Jan 2006, 15:04")
}
