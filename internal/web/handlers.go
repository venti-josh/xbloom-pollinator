package web

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

const (
	cardTrouble = "This couldn’t be saved to the memory card. Try again."
	unreadable  = "This file can’t be read."
	noRecipe    = "There is no such recipe."
)

func recipePath(id string) string { return "/recipes/" + url.PathEscape(id) }

// row is a recipe in a list.
type row struct {
	ID, Name           string
	Dose, Water, Grind string
	GrindSize          string
	Trouble            string // why it cannot be brewed
	OnlyDial           bool   // it cannot be brewed yet, but can go on a dial
}

func rowOf(r recipe.Recipe) row {
	size := strconv.Itoa(r.Grind)
	grind := "grind " + size
	if r.Grind == 0 {
		size, grind = "Off", "ground coffee"
	}
	name := r.Name
	if name == "" {
		name = r.ID
	}
	return row{ID: r.ID, Name: name, Dose: strconv.FormatFloat(r.DoseG, 'f', -1, 64) + " g", Water: strconv.Itoa(water(r)+r.Bypass.VolumeML) + " ml", Grind: grind, GrindSize: size, OnlyDial: r.NoBrew() != ""}
}

// listed is a recipe in the one list on the first page, with the dials it is on.
type listed struct {
	row
	Dials  []string // the letters
	Note   string
	Update []string // the fields of the dials that have an older version
	Gone   bool     // it is deleted, and still on a dial
}

type homeView struct {
	Problem    string
	Rows       []listed
	Stale      bool
	AllKnown   bool
	Unknown    string // the dials of which it is not known what they have
	Choosable  bool   // there are recipes for the dials
	Deleted    []deletedView
	Unreadable bool
}

type deletedView struct{ ID, Name, When string }

// rows are the recipes of the library.
func (s *server) rows() ([]row, error) {
	entries, err := s.lib.List()
	if err != nil {
		slog.Error("could not read the recipes", "error", err)
	}
	var out []row
	for _, e := range entries {
		v := rowOf(e.Recipe)
		switch {
		case e.ParseError != "":
			v = row{ID: e.Recipe.ID, Name: e.Recipe.ID, Trouble: unreadable}
		case len(e.Problems) > 0:
			v.Trouble = "Needs fixing"
		}
		out = append(out, v)
	}
	return out, err
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	status := s.look().view()
	b := homeView{AllKnown: true}
	if err := s.svc.Problem(); err != nil {
		b.Problem = err.Error()
	}
	recipes, err := s.rows()
	b.Unreadable = err != nil
	b.Choosable = slices.ContainsFunc(recipes, func(v row) bool { return v.Trouble == "" })

	// The dials' recipes come first, in the order of the dials, and each once.
	d := s.svc.Dial()
	b.Stale = d.Stale
	var unknown []string
	older := map[string][]string{} // the dials, by the ID of their recipe
	for i, slot := range d.Slots {
		letter := core.Slot(i).String()
		if !slot.Known {
			b.AllKnown = false
			unknown = append(unknown, letter)
			continue
		}
		v := rowOf(*slot.Snapshot)
		gone := slot.Library == core.LibraryDeleted
		at := slices.IndexFunc(b.Rows, func(l listed) bool { return l.ID == v.ID })
		if at < 0 {
			at = len(b.Rows)
			if in := slices.IndexFunc(recipes, func(r row) bool { return r.ID == v.ID }); in >= 0 && !gone {
				v = recipes[in]
				recipes = slices.Delete(recipes, in, in+1)
			}
			b.Rows = append(b.Rows, listed{row: v, Gone: gone})
		}
		l := &b.Rows[at]
		l.Dials = append(l.Dials, letter)
		switch slot.Library {
		case core.LibraryEdited:
			l.Update = append(l.Update, strings.ToLower(letter))
			older[v.ID] = append(older[v.ID], letter)
			l.Note = "Edited since. Dial " + and(older[v.ID]) + " has the older version."
			if len(l.Update) > 1 {
				l.Note = "Edited since. Dials " + and(older[v.ID]) + " have the older version."
			}
		case core.LibraryDeleted:
			l.Note = "Deleted from your recipes."
		case core.LibraryUnreadable:
			if l.Trouble == "" {
				l.Trouble = unreadable
			}
		}
	}
	switch b.Unknown = and(unknown); len(unknown) {
	case 0:
	case 1:
		b.Unknown = "dial " + b.Unknown
	default:
		b.Unknown = "dials " + b.Unknown
	}
	for _, v := range recipes {
		b.Rows = append(b.Rows, listed{row: v})
	}
	for _, d := range s.bin.look(s.lib.Deleted) {
		// The list can be a little old, and a dial's recipe has its own button.
		if slices.ContainsFunc(b.Rows, func(v listed) bool { return v.ID == d.ID }) {
			continue
		}
		name := d.Name
		if name == "" {
			name = d.ID
		}
		b.Deleted = append(b.Deleted, deletedView{d.ID, name, clock(d.When, s.now())})
	}

	n := s.noticeOf(r)
	// What is said elsewhere on the page is not said twice, and a dial with a
	// deleted recipe has the button.
	if slices.ContainsFunc(b.Rows, func(v listed) bool { return v.Gone && v.ID == n.GetBack }) {
		n.GetBack = ""
	}
	if n.Text == b.Problem {
		n = notice{}
	} else if status.Outcome != "" {
		n.Text = strings.TrimSpace(strings.Replace(n.Text, status.Outcome, "", 1))
	}
	s.render(w, http.StatusOK, "home", page{Title: "xBloom", Notice: n, Status: status, Home: true, Card: true, Body: b})
}

// and joins letters as they are said: A, B and C.
func and(letters []string) string {
	last := len(letters) - 1
	if last < 1 {
		return strings.Join(letters, "")
	}
	return strings.Join(letters[:last], ", ") + " and " + letters[last]
}

type slotView struct {
	Letter, Field string // "A", "a"
	Known         bool
	Row           row
	Chosen        string // after a refusal
}

type dialsView struct {
	Slots   []slotView
	Recipes []row
}

// dials is where the recipes for all three are chosen.
func (s *server) dials(w http.ResponseWriter, r *http.Request) {
	var b dialsView
	n := s.noticeOf(r)
	var err error
	if b.Recipes, err = s.rows(); err != nil && n.Text == "" {
		n.Text = "The recipes can’t be read from the memory card."
	}
	for i, slot := range s.svc.Dial().Slots {
		letter := core.Slot(i).String()
		v := slotView{Letter: letter, Field: strings.ToLower(letter), Known: slot.Known}
		v.Chosen = r.URL.Query().Get(v.Field)
		if slot.Known {
			v.Row = rowOf(*slot.Snapshot)
		}
		b.Slots = append(b.Slots, v)
	}
	s.render(w, http.StatusOK, "dials", page{Title: "Dials", Notice: n, Status: s.look().view(), Card: true, Body: b})
}

type hourChoice struct {
	Hours    int
	Text     string
	Selected bool
}

type settingsView struct {
	Agents bool
	Hours  []hourChoice
}

func (s *server) showSettings(w http.ResponseWriter, r *http.Request) {
	settings := s.svc.Settings()
	b := settingsView{Agents: settings.AgentStartEnabled}
	hours := []int{1, 2, 4, 8, 24, 0}
	if !slices.Contains(hours, settings.ReleaseHours) {
		hours = append(hours, settings.ReleaseHours)
	}
	for _, h := range hours {
		b.Hours = append(b.Hours, hourChoice{h, hourText(h), h == settings.ReleaseHours})
	}
	s.render(w, http.StatusOK, "settings", page{Title: "Settings", Notice: s.noticeOf(r), Body: b})
}

func hourText(h int) string {
	switch h {
	case 0:
		return "I say so"
	case 1:
		return "1 hour"
	}
	return strconv.Itoa(h) + " hours"
}

// find returns a recipe's entry, or answers the request and returns false.
func (s *server) find(w http.ResponseWriter, id string) (library.Entry, bool) {
	e, err := s.lib.Get(id)
	switch {
	case err == nil:
		return e, true
	case errors.Is(err, library.ErrNotFound):
		s.message(w, http.StatusNotFound, s.gone("This recipe was deleted.", id))
	case errors.Is(err, library.ErrBadID):
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
	default:
		slog.Error("could not read a recipe", "id", id, "error", err)
		s.message(w, http.StatusInternalServerError, notice{Text: "This recipe can’t be read from the memory card."})
	}
	return e, false
}

type confirmView struct {
	Row    row
	Ground bool // the coffee is already ground
	Other  bool // it is brewed into another cup than the Omni dripper
	// Shown is unset while something is loaded or brewing: then there is the
	// status and Cancel, and nothing else.
	Shown   bool
	Ready   bool // the question can be asked
	Token   string
	Trouble string
}

// confirm is the step before a brew, and the only place that asks the core for a
// token, if the machine can brew. The token comes before the recipe: if somebody
// edits it in between, the token is for the older one and the core refuses it,
// rather than being for one that was never shown.
func (s *server) confirm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	status := s.look().view()
	b := confirmView{Ready: status.Ready, Shown: status.Free}
	var refused error
	if b.Ready {
		if b.Token, refused = s.svc.BrewToken(id); refused == nil {
			s.asked.claim(b.Token, s.now())
		}
	}
	e, ok := s.find(w, id)
	if !ok {
		return
	}
	b.Row, b.Ground = rowOf(e.Recipe), e.Recipe.Grind == 0
	b.Other = e.Recipe.Cup == recipe.OtherCup
	if refused != nil {
		b.Trouble = refused.Error()
	}
	n := s.noticeOf(r)
	if n.machine && !b.Ready { // the status says why
		n = notice{}
	}
	s.render(w, http.StatusOK, "confirm", page{Title: "Brew " + b.Row.Name, Notice: n, Status: status, Card: true, Asking: b.Token != "", Recipe: id, Body: b})
}

// attempt is one token on its way through Brew.
type attempt struct {
	done chan struct{}
	// Set before done is closed.
	err   error
	shown bool // the core's activity, and so the status, tells how it went
}

// tooSoon is how long after the question came up a tap on Brew is no answer to
// it, but the second half of a double tap on what was there before. The script
// lets such a tap pass without a word; this is for a page without it, or before
// it has loaded.
const tooSoon = 600 * time.Millisecond

var errTooSoon = errors.New("That tap came as the page opened, so nothing was started. Check the cup and the water, then tap Brew.")

// brew passes a confirmed brew on to the core, once for each token. The same
// form sent again, by a double tap or a reload, gets the answer to the first: it
// waits for a brew that is being started and never starts another.
func (s *server) brew(w http.ResponseWriter, r *http.Request) {
	id, token := r.PostForm.Get("id"), r.PostForm.Get("token")
	if r.PostForm.Get("confirmed") != "yes" {
		s.notBrewed(w, r, id, core.ErrNotConfirmed)
		return
	}
	if at, ok := s.asked.get(token); ok && s.now().Sub(at) < tooSoon {
		s.notBrewed(w, r, id, errTooSoon)
		return
	}
	a, again := s.brews.claim(id+" "+token, &attempt{done: make(chan struct{})})
	over := false
	if again {
		select {
		case <-a.done:
			over = true
		default:
		}
		select {
		case <-a.done:
		case <-r.Context().Done():
			return
		}
	} else {
		s.start(r, a, id, token)
	}
	switch {
	case over && a.err == nil: // a page from before that brew
		s.notBrewed(w, r, id, core.ErrBadToken)
	case !over && (a.err == nil || a.shown):
		send(w, r, "/")
	default:
		s.notBrewed(w, r, id, a.err)
	}
}

func (s *server) start(r *http.Request, a *attempt, id, token string) {
	defer close(a.done)
	a.err = core.ErrNotAcknowledged // if Brew panics
	before, _ := s.svc.Activity()
	e, _ := s.lib.Get(id) // the core refuses the token if this is not what was confirmed
	a.err = during(&s.starting, func() error { return s.svc.Brew(r.Context(), id, token, true, owner) })
	after, _ := s.svc.Activity()
	a.shown = after.Kind == core.KindBrew && after.RecipeID == id && after.Author == owner && !after.Started.Equal(before.Started)
	if a.shown {
		s.water.set(after, water(e.Recipe))
	}
	if a.err != nil {
		slog.Info("a brew from the page did not start", "reason", a.err)
	}
}

// notBrewed goes back to the confirm step, which has a new token, with the
// reason.
func (s *server) notBrewed(w http.ResponseWriter, r *http.Request, id string, err error) {
	switch _, missing := s.lib.Get(id); {
	case missing == nil:
		machine := errors.Is(err, core.ErrMachineOff) || errors.Is(err, core.ErrNotReady) || errors.Is(err, core.ErrBusy)
		s.tell(w, r, recipePath(id)+"/brew", notice{Text: err.Error(), machine: machine})
	case errors.Is(missing, library.ErrNotFound):
		s.tell(w, r, "/", s.gone("That recipe was deleted, so nothing was brewed.", id))
	default:
		s.tell(w, r, "/", notice{Text: err.Error()})
	}
}

// during counts a call that is going on, for the status.
func during(n *atomic.Int32, call func() error) error {
	n.Add(1)
	defer n.Add(-1)
	return call()
}

func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	before, _ := s.svc.Activity()
	writing := s.writing.Load() > 0
	name := ""
	_, pouring := s.svc.MayBePouring()
	if before.Kind == core.KindBrew && (before.Outcome == core.Running || s.svc.MayBeLoaded() || pouring && before.Outcome == core.LinkLost) {
		name = before.RecipeName
	}
	err := during(&s.cancelling, func() error {
		err := s.svc.Cancel(r.Context())
		now, _ := s.svc.Activity()
		s.lastCancel.set(s.now(), err == nil, name, now)
		return err
	})
	text := "" // what the status does not say
	switch {
	case err != nil:
		slog.Warn("a cancel was not confirmed", "reason", err)
		text = inWords(err.Error())
	case writing:
		text = "Writing to the dials was cancelled. Nothing is loaded or brewing."
	default:
		if v := s.look().view(); v.Cancelled == "" && s.cancelling.Load() == 0 { // the bar goes on as before
			text = "The machine took the cancel, but hasn’t said that it is at rest. Look at it to be sure."
		}
	}
	switch {
	case r.PostForm.Has("dose"): // from the editor, without script
		e := typed(r.PostForm.Get("id"), r.PostForm)
		if text == "" {
			text = "Cancelled."
		}
		e.Message = notice{Text: text + " What you typed is still here, and not saved."}
		s.open(w, r, e)
	case text == "", err == nil && writing && r.Header.Get("Accept") == "application/json": // the bar says it
		send(w, r, "/")
	default:
		if v := s.look().view(); v.Detail == text || v.Outcome == text {
			reply(w, r, "/", text)
			return
		}
		s.tell(w, r, "/", notice{Text: text})
	}
}

func (s *server) dial(w http.ResponseWriter, r *http.Request) {
	var ids [3]string
	chosen := url.Values{}
	for i := range ids {
		field := strings.ToLower(core.Slot(i).String())
		if ids[i] = r.PostForm.Get(field); ids[i] != "" {
			chosen.Set(field, ids[i])
		}
	}
	err := during(&s.writing, func() error { return s.svc.PutOnDial(r.Context(), ids, owner) })
	if unknown := (*core.SlotsUnknownError)(nil); errors.As(err, &unknown) {
		chosen.Set("n", s.notices.put(notice{Text: err.Error()}))
		send(w, r, "/dials?"+chosen.Encode())
		return
	}
	s.outcome(w, r, "/", err)
}

// outcome goes on to a page, with what went wrong if anything did.
func (s *server) outcome(w http.ResponseWriter, r *http.Request, to string, err error) {
	if err != nil {
		slog.Warn("the page could not do what was asked", "path", r.URL.Path, "reason", err)
		s.tell(w, r, to, notice{Text: err.Error()})
		return
	}
	send(w, r, to)
}

func (s *server) release(w http.ResponseWriter, r *http.Request) {
	err := s.svc.Release()
	if err == nil {
		s.awaitRelease(r)
	}
	s.outcome(w, r, "/", err)
}

// awaitRelease gives the link a second to be let go, so that the next page does
// not begin with "Letting go".
func (s *server) awaitRelease(r *http.Request) {
	limit := time.NewTimer(time.Second)
	defer limit.Stop()
	updates, unsubscribe := s.owner.Subscribe()
	defer unsubscribe()
	for {
		select {
		case st, open := <-updates:
			if !open || st.Link == link.Released {
				return
			}
		case <-limit.C:
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (s *server) acquire(w http.ResponseWriter, r *http.Request) {
	err := s.svc.Acquire()
	if id := r.PostForm.Get("id"); id != "" && err == nil { // from the confirm step
		send(w, r, recipePath(id)+"/brew")
		return
	}
	s.outcome(w, r, "/", err)
}

// settings changes the ones that are given and leaves the others.
func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	s.setting.Lock()
	defer s.setting.Unlock()
	next := s.svc.Settings()
	switch r.PostForm.Get("agents") {
	case "on":
		next.AgentStartEnabled = true
	case "off":
		next.AgentStartEnabled = false
	}
	if hours := r.PostForm.Get("hours"); hours != "" {
		n, err := strconv.Atoi(hours)
		if err != nil {
			n = -1 // which the core refuses
		}
		next.ReleaseHours = n
	}
	s.outcome(w, r, "/settings", s.svc.SetSettings(next))
}
