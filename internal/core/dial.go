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
// Until the first frame of the write is sent, also while a machine that sleeps is
// woken, the end of ctx ends the call; after that nothing but a lost link does.
// ErrPresetsNotSaved means that the machine may hold anything, and the dial is
// stale.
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
		return dialCancelled(err)
	}

	s.mu.Lock()
	before, err := s.state.Dial, s.inTheWay()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	w := &presetWrite{s: s, o: o, link: st}
	// On disk before the first preset is on its way, so that a power cut from
	// here on is found at the next start.
	if err := s.change(func(st *state) { st.Dial.Stale = true }); err != nil {
		return err
	}
	a := Activity{Kind: KindDial, Author: author}
	for i, r := range recipes {
		a.Slots[i] = r.Name
	}
	err = w.claim(st.Machine.State)
	if err == nil {
		w.activity, err = s.startActivity(o, a)
	}
	if err != nil { // nothing was sent
		w.yield()
		s.change(func(st *state) { st.Dial.Stale = before.Stale }) // Problem tells about an error
		if linkGone(err) {
			return errDialUntouched.because(err)
		}
		return err
	}
	return w.run(frames, recipes)
}

var errDialUntouched = ErrLinkLost.saying("Lost the link to the machine. The recipes on the dials were not changed.")

// dialCancelled gives a cancelled preset write its own text.
func dialCancelled(err error) error {
	if err == error(ErrCancelled) {
		return ErrCancelled.saying("Writing to the dials was cancelled. The recipes on them were not changed.")
	}
	return err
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
	o        *operation
	link     link.Status // when it began
	activity *activity
}

// claim is called right before frames are sent, after the write to the memory
// card, which can take seconds: someone may have used the machine meanwhile. The machine must be in the given state, on the same link. If it
// shows Loading, claim waits for that to end first. From here to yield Cancel is
// refused.
func (w *presetWrite) claim(want protocol.State) error {
	w.awaitLoaded()
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if w.o.ctx.Err() != nil {
		return dialCancelled(context.Cause(w.o.ctx))
	}
	if !w.s.sameLink(w.link) {
		return link.ErrLinkLost
	}
	switch w.s.owner.Status().Machine.State {
	case want:
	case protocol.Loading:
		return errStillLoading
	case protocol.Resting, protocol.Asleep:
		return errRestsAgain
	default:
		return errByHand
	}
	w.o.sending = true
	return nil
}

func (w *presetWrite) yield() {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.o.sending = false
}

// awaitLoaded waits while the machine shows Loading, for loadWait at most, and
// sends nothing. A real machine shows it for about a second after a session
// start, by itself (docs/protocol.md, "Machine states"). The owner hides that
// only until a recipe has been sent on the connection. Cancel is allowed
// meanwhile, and ends the wait of a write that it ends.
func (w *presetWrite) awaitLoaded() {
	loading := func(st link.Status) bool {
		return st.Link == link.Connected && st.Machine.State == protocol.Loading
	}
	if !loading(w.s.owner.Status()) {
		return
	}
	limit := w.s.clock.NewTimer(loadWait)
	defer limit.Stop()
	updates, unsubscribe := w.s.owner.Subscribe()
	defer unsubscribe()
	for {
		select {
		case st, open := <-updates:
			if !open || !loading(st) {
				return
			}
		case <-limit.C():
			return
		case <-w.o.ctx.Done():
			return
		}
	}
}

var errStillLoading = ErrNotReady.saying("The machine did not come to rest in time, so the recipes on the dials were not changed. Try again in a moment.")

var errRestsAgain = ErrNotReady.saying("The machine went to rest just now, so the recipes on the dials were not changed. Try again.")

var errByHand = ErrNotReady.saying("Someone used the machine just now, so the recipes on the dials were not changed. Try again when it is at rest.")

// run follows docs/protocol.md, "Dial presets".
func (w *presetWrite) run(frames [][]byte, recipes [3]recipe.Recipe) error {
	err := w.presets(frames)
	w.yield()
	if err != nil {
		known, outcome := ErrPresetsNotSaved, Unknown
		if linkGone(err) {
			known, outcome = known.saying("Lost the link to the machine while writing the dials. If it shows RETRY, try turning it off and on. Then write all three again."), LinkLost
		}
		w.s.finish(w.activity, outcome, known.Message)
		return known.because(err)
	}
	now := w.s.clock.Now()
	err = w.s.change(func(st *state) {
		st.Dial = dialState{}
		for i, r := range recipes {
			st.Dial.Slots[i] = &savedSlot{Recipe: r, WrittenAt: now.UTC()}
		}
	})
	if err != nil {
		unsaved := ErrNotSaved.saying("The recipes are on the dials, but this could not be saved to the memory card. Write all three again.").because(err)
		w.s.finish(w.activity, Unknown, unsaved.Message)
		return unsaved
	}
	w.s.finish(w.activity, Done, "")
	return nil
}

const presetCode = 0x2CF6

// presets writes the three as the xBloom app does: from the mode the machine is
// in, each one after the machine has acknowledged the one before. It returns nil
// if the machine reported them saved and then rested. The two reports can arrive
// swapped.
func (w *presetWrite) presets(frames [][]byte) error {
	last := len(frames) - 1
	for _, f := range frames[:last] {
		err := w.send(f, func(e protocol.Event) bool { return e.Kind == protocol.KindAck && e.Cmd == presetCode }, presetWait)
		if err != nil {
			return err
		}
	}
	var acked, saved, rested bool
	return w.send(frames[last], func(e protocol.Event) bool {
		switch {
		case e.Kind == protocol.KindAck && e.Cmd == presetCode:
			acked = true
		case e.Kind == protocol.KindState && e.State == protocol.PresetsSaved:
			saved = true
		case e.Kind == protocol.KindState && atEase(e.State):
			rested = acked || saved
		}
		return saved && rested
	}, saveWait)
}

func atEase(s protocol.State) bool { return s == protocol.Idle || s == protocol.AutoSelector }

// send never depends on the caller. A connection that has replaced the one the
// write began on gets nothing, nor does a machine that someone has begun to use.
// One that reports its five minutes of rest between two presets gets the others:
// half a set would leave it stuck.
func (w *presetWrite) send(frame []byte, wait func(protocol.Event) bool, timeout time.Duration) error {
	if !w.s.sameLink(w.link) {
		return link.ErrLinkLost
	}
	switch s := w.s.owner.Status().Machine.State; {
	case atEase(s), s == protocol.SavingPresets, s == protocol.Loading, s == protocol.Resting:
	default:
		return errByHand
	}
	_, err := w.s.owner.Send(context.Background(), oneStep(frame), wait, timeout)
	return err
}
