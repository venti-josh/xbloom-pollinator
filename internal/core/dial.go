package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Slot is one of the machine's three dials.
type Slot int

const (
	A Slot = iota
	B
	C
)

func (s Slot) String() string { return string(rune('A' + int(s))) }

// LibraryState compares a slot with its recipe in the library now.
type LibraryState string

const (
	LibrarySame       LibraryState = "same"
	LibraryEdited     LibraryState = "edited"
	LibraryDeleted    LibraryState = "deleted"
	LibraryUnreadable LibraryState = "unreadable" // the file cannot be read or understood
)

// DialSlot is what was last written to a slot. If Known is false nothing is
// recorded and the rest is empty.
type DialSlot struct {
	RecipeID  string
	Snapshot  *recipe.Recipe // the recipe as it was written
	Known     bool
	WrittenAt time.Time
	Library   LibraryState
}

// Dial is what is on the machine's dial, as far as is known.
type Dial struct {
	Slots  [3]DialSlot
	Source string // "pi-record": what this service wrote, not read from the machine
	// Stale says that a later write was not confirmed: the machine may hold the
	// slots below, the newer ones or neither, until all three are written again.
	Stale bool
}

// Dial returns the record of the dial. Recipes changed from the official app
// are not in it.
func (s *Service) Dial() Dial {
	s.mu.Lock()
	saved := s.state.Dial
	s.mu.Unlock()
	d := Dial{Source: "pi-record", Stale: saved.Stale}
	for i, slot := range saved.Slots {
		if slot == nil {
			continue
		}
		r := slot.Recipe
		r.Pours = slices.Clone(r.Pours)
		d.Slots[i] = DialSlot{RecipeID: r.ID, Snapshot: &r, Known: true, WrittenAt: slot.WrittenAt, Library: s.compare(r)}
	}
	return d
}

func (s *Service) compare(r recipe.Recipe) LibraryState {
	e, err := s.lib.Get(r.ID)
	switch {
	case errors.Is(err, library.ErrNotFound):
		return LibraryDeleted
	case err != nil || e.ParseError != "":
		return LibraryUnreadable
	case string(e.Recipe.YAML()) != string(r.YAML()):
		return LibraryEdited
	}
	return LibrarySame
}

// PutOnDial writes the recipes with these IDs to the slots A, B and C. An empty
// ID keeps what is recorded for that slot, as it was written then. The machine
// takes only all three at once, so slots that are neither given nor known are
// refused with a *SlotsUnknownError. It never starts a brew.
//
// Until the first frame is sent, the end of ctx ends the call; after that
// nothing but a lost link does. ErrPresetsNotSaved means that the machine may
// hold anything, and the dial is stale.
func (s *Service) PutOnDial(ctx context.Context, ids [3]string, author string) error {
	o, err := s.begin(KindDial)
	if err != nil {
		return err
	}
	defer s.end(o)
	recipes, err := s.recipesFor(ids)
	if err != nil {
		return err
	}
	frames, err := protocol.SavePresets(recipes[A], recipes[B], recipes[C])
	if err != nil {
		return ErrNoRecipe.saying("The machine cannot take one of these recipes.").because(err)
	}
	st, err := s.ready(ctx, o)
	if err != nil {
		return err
	}

	s.mu.Lock()
	auto := st.Machine.State == protocol.AutoSelector || s.state.Dial.AutoAfter
	s.mu.Unlock()
	// Kept on disk until the mode is back, for a write that cannot do it.
	if err := s.change(func(st *state) { st.Dial.AutoAfter = auto }); err != nil {
		return err
	}
	a := Activity{Kind: KindDial, Author: author}
	for i, r := range recipes {
		a.Slots[i] = r.Name
	}
	w := &presetWrite{s: s, link: st, activity: s.startActivity(o, a, st), auto: auto}
	return w.run(frames, recipes)
}

func (s *Service) recipesFor(ids [3]string) (recipes [3]recipe.Recipe, err error) {
	s.mu.Lock()
	saved := s.state.Dial.Slots
	s.mu.Unlock()
	var unknown []Slot
	for i, id := range ids {
		switch {
		case id != "":
			if recipes[i], err = s.recipe(id); err != nil {
				return recipes, err
			}
		case saved[i] != nil:
			recipes[i] = saved[i].Recipe
		default:
			unknown = append(unknown, Slot(i))
		}
	}
	if unknown != nil {
		return recipes, &SlotsUnknownError{unknown}
	}
	return recipes, nil
}

type presetWrite struct {
	s        *Service
	link     link.Status // when it began
	activity *activity
	auto     bool // the mode to go back to
}

// run follows docs/protocol.md, "Dial presets".
func (w *presetWrite) run(frames [][]byte, recipes [3]recipe.Recipe) error {
	if err := w.toPro(); err != nil {
		return w.fail(err, false)
	}
	// On disk before the first preset is on its way, so that a power cut from
	// here on is found at the next start.
	if err := w.s.change(func(st *state) { st.Dial.Stale = true }); err != nil {
		return w.fail(err, false)
	}
	if err := w.presets(frames); err != nil {
		return w.fail(err, true)
	}
	restored := w.restore()
	now := w.s.clock.Now()
	err := w.s.change(func(st *state) {
		st.Dial = dialState{AutoAfter: w.auto && !restored}
		for i, r := range recipes {
			st.Dial.Slots[i] = &savedSlot{Recipe: r, WrittenAt: now.UTC()}
		}
	})
	if err != nil {
		unsaved := ErrNotSaved.saying("The recipes are on the dial, but this could not be saved to the memory card. Write all three again.").because(err)
		w.s.finish(w.activity, Unknown, unsaved.Message)
		return unsaved
	}
	if !restored {
		w.s.finish(w.activity, Done, ErrModeNotRestored.Message)
		return ErrModeNotRestored
	}
	w.s.finish(w.activity, Done, "")
	return nil
}

var modeCode = commandCode(protocol.SetMode(false))

// toPro brings the machine to Pro mode, and gives it a moment there.
func (w *presetWrite) toPro() error {
	wasIdle := w.link.Machine.State == protocol.Idle
	err := w.send([]protocol.Step{
		{Frame: protocol.SessionStart(), Wait: 500 * time.Millisecond},
		{Frame: protocol.SetMode(false)},
	}, func(e protocol.Event) bool {
		// One that was idle already may have no new state to report.
		return e.Kind == protocol.KindState && e.State == protocol.Idle ||
			wasIdle && e.Kind == protocol.KindAck && e.Cmd == modeCode
	}, modeWait)
	if err != nil {
		return err
	}
	settle := w.s.clock.NewTimer(protocol.PresetSettle)
	defer settle.Stop()
	<-settle.C()
	switch w.s.owner.Status().Machine.State {
	case protocol.Idle, protocol.Loading, protocol.Unknown:
		return nil
	}
	return ErrNotReady.saying("The machine was used by hand just now. Try again.")
}

var errRejected = errors.New("core: the machine is in Auto mode and rejected the presets")

// presets writes the three, and returns nil if the machine reported them saved
// and then rested. The two reports can arrive swapped.
func (w *presetWrite) presets(frames [][]byte) error {
	var steps []protocol.Step
	for _, f := range frames {
		steps = append(steps, protocol.Step{Frame: f, Wait: protocol.PresetGap})
	}
	steps[len(steps)-1].Wait = 0
	var saving, saved, rested, rejected bool
	err := w.send(steps, func(e protocol.Event) bool {
		if e.Kind != protocol.KindState {
			return false
		}
		switch e.State {
		case protocol.SavingPresets:
			saving = true
		case protocol.PresetsSaved:
			saved = true
		case protocol.Idle:
			rested = saving || saved
		case protocol.AutoSelector:
			rejected = true
		}
		return saved && rested || rejected
	}, saveWait)
	switch {
	case rejected:
		return errRejected
	case errors.Is(err, link.ErrTimeout) && saved && w.s.owner.Status().Machine.State == protocol.Idle:
		return nil
	}
	return err
}

// restore puts the mode back, and reports whether that is known to have worked.
func (w *presetWrite) restore() bool {
	if !w.auto {
		return true
	}
	return nil == w.send(oneStep(protocol.SetMode(true)), func(e protocol.Event) bool {
		return e.Kind == protocol.KindState && e.State == protocol.AutoSelector ||
			e.Kind == protocol.KindAck && e.Cmd == modeCode
	}, modeWait)
}

// send never depends on the caller. A connection that has replaced the one the
// write began on gets nothing.
func (w *presetWrite) send(steps []protocol.Step, wait func(protocol.Event) bool, timeout time.Duration) error {
	if !w.s.sameLink(w.link) {
		return link.ErrLinkLost
	}
	_, err := w.s.owner.Send(context.Background(), steps, wait, timeout)
	return err
}

// fail ends a write that did not succeed. begun says that presets may have
// reached the machine; the disk already says stale then.
func (w *presetWrite) fail(err error, begun bool) error {
	outcome := Unknown
	var known *Error
	switch {
	case linkGone(err) && begun:
		known, outcome = ErrPresetsNotSaved.saying("Lost the link to the machine while writing the dial. If it shows RETRY, turn it off and on. Then write all three again."), LinkLost
	case linkGone(err):
		known, outcome = ErrLinkLost.saying("Lost the link to the machine. The recipes on the dial were not changed."), LinkLost
	case begun:
		known = ErrPresetsNotSaved
	case !errors.As(err, &known):
		known, outcome = ErrNotAcknowledged.saying("The machine did not go to Pro mode. The recipes on the dial were not changed."), Refused
	default:
		outcome = Refused
	}
	known = known.because(err)
	if w.restore() {
		// If this cannot be saved, the next write goes back to Auto mode, which
		// is where the machine is now. Problem tells about the card.
		w.s.change(func(st *state) { st.Dial.AutoAfter = false })
	} else {
		known = known.saying(sentences(known.Message, "The machine may also have been left in Pro mode: press its middle dial three times for Auto."))
	}
	w.s.finish(w.activity, outcome, known.Message)
	return known
}
