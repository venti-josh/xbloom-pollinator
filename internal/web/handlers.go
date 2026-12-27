package web

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
}

func rowOf(r recipe.Recipe) row {
	water := 0
	for _, p := range r.Pours {
		water += p.VolumeML
	}
	size := strconv.Itoa(r.Grind)
	grind := "grind " + size
	if r.Grind == 0 {
		size, grind = "Off", "ground coffee"
	}
	name := r.Name
	if name == "" {
		name = r.ID
	}
	return row{ID: r.ID, Name: name, Dose: strconv.FormatFloat(r.DoseG, 'f', -1, 64) + " g", Water: strconv.Itoa(water) + " ml", Grind: grind, GrindSize: size}
}

type slotView struct {
	Letter, Field         string // "A", "a"
	Known                 bool
	Row                   row
	Note                  string
	Brew, Update, Deleted bool
	Chosen                string // in the form, after a refusal
}

type hourChoice struct {
	Hours    int
	Text     string
	Selected bool
}

type homeView struct {
	Problem    string
	Slots      []slotView
	Stale      bool
	AllKnown   bool
	Choosing   bool // the form is open
	Recipes    []row
	Unreadable bool
	Agents     bool
	Hours      []hourChoice
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	status := s.look().view()
	b := homeView{AllKnown: true}
	if err := s.svc.Problem(); err != nil {
		b.Problem = err.Error()
	}

	query := r.URL.Query()
	d := s.svc.Dial()
	b.Stale = d.Stale
	for i, slot := range d.Slots {
		letter := core.Slot(i).String()
		v := slotView{Letter: letter, Field: strings.ToLower(letter), Known: slot.Known}
		v.Chosen = query.Get(v.Field)
		b.Choosing = b.Choosing || v.Chosen != ""
		b.AllKnown = b.AllKnown && slot.Known
		if slot.Known {
			v.Row = rowOf(*slot.Snapshot)
			switch slot.Library {
			case core.LibrarySame:
				v.Brew = true
			case core.LibraryEdited:
				v.Note, v.Update = "Edited since. The dial has the older version.", true
			case core.LibraryDeleted:
				v.Note, v.Deleted = "Deleted from your recipes.", true
			case core.LibraryUnreadable:
				v.Note = "Its file can’t be read now."
			}
		}
		b.Slots = append(b.Slots, v)
	}

	entries, err := s.lib.List()
	if err != nil {
		slog.Error("could not read the recipes", "error", err)
		b.Unreadable = true
	}
	for _, e := range entries {
		v := rowOf(e.Recipe)
		switch {
		case e.ParseError != "":
			v = row{ID: e.Recipe.ID, Name: e.Recipe.ID, Trouble: unreadable}
		case len(e.Problems) > 0:
			v.Trouble = "Needs fixing"
		}
		b.Recipes = append(b.Recipes, v)
	}

	settings := s.svc.Settings()
	b.Agents = settings.AgentStartEnabled
	hours, listed := []int{1, 2, 4, 8, 24, 0}, false
	for _, h := range hours {
		listed = listed || h == settings.ReleaseHours
	}
	if !listed {
		hours = append(hours, settings.ReleaseHours)
	}
	for _, h := range hours {
		b.Hours = append(b.Hours, hourChoice{h, hourText(h), h == settings.ReleaseHours})
	}

	n := s.noticeOf(r)
	// What is said elsewhere on the page is not said twice.
	if n.Text == b.Problem {
		n = notice{}
	} else if status.Outcome != "" {
		n.Text = strings.TrimSpace(strings.Replace(n.Text, status.Outcome, "", 1))
	}
	s.render(w, http.StatusOK, "home", page{Title: "xBloom", Notice: n, Status: &status, Body: b})
}

func hourText(h int) string {
	switch h {
	case 0:
		return "Until I take it back"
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
		n := notice{Text: noRecipe}
		if versions, err := s.lib.History(id); err == nil && len(versions) > 0 {
			n = deletedNotice("This recipe was deleted.", id)
		}
		s.message(w, http.StatusNotFound, n)
	case errors.Is(err, library.ErrBadID):
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
	default:
		slog.Error("could not read a recipe", "id", id, "error", err)
		s.message(w, http.StatusInternalServerError, notice{Text: "This recipe can’t be read from the memory card."})
	}
	return e, false
}

func deletedNotice(text, id string) notice {
	return notice{Text: text, Link: recipePath(id) + "/history", LinkText: "Get it back"}
}

type confirmView struct {
	Row     row
	Ground  bool // the coffee is already ground
	Token   string
	Trouble string
}

// confirm is the step before a brew, and the only place that asks the core for a
// token. The token comes before the recipe: if somebody edits it in between, the
// token is for the older one and the core refuses it, rather than being for one
// that was never shown.
func (s *server) confirm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	token, refused := s.svc.BrewToken(id)
	e, ok := s.find(w, id)
	if !ok {
		return
	}
	status := s.look().view()
	b := confirmView{Row: rowOf(e.Recipe), Ground: e.Recipe.Grind == 0, Token: token}
	if refused != nil {
		b.Trouble = refused.Error()
	}
	s.render(w, http.StatusOK, "confirm", page{Title: "Brew " + b.Row.Name, Notice: s.noticeOf(r), Status: &status, Body: b})
}

// attempt is one token on its way through Brew.
type attempt struct {
	done chan struct{}
	// Set before done is closed.
	err   error
	shown bool // the core's activity, and so the status, tells how it went
}

// brew passes a confirmed brew on to the core, once for each token. The same
// form sent again, by a double tap or a reload, gets the answer to the first: it
// waits for a brew that is being started and never starts another.
func (s *server) brew(w http.ResponseWriter, r *http.Request) {
	id, token := r.PostForm.Get("id"), r.PostForm.Get("token")
	if r.PostForm.Get("confirmed") != "yes" {
		s.notBrewed(w, r, id, core.ErrNotConfirmed)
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
	s.starting.Add(1)
	defer s.starting.Add(-1)
	a.err = s.svc.Brew(r.Context(), id, token, true, owner)
	after, _ := s.svc.Activity()
	a.shown = after.Kind == core.KindBrew && after.RecipeID == id && after.Author == owner && !after.Started.Equal(before.Started)
	if a.err != nil {
		slog.Info("a brew from the page did not start", "reason", a.err)
	}
}

// notBrewed goes back to the confirm step, which has a new token, with the
// reason.
func (s *server) notBrewed(w http.ResponseWriter, r *http.Request, id string, err error) {
	switch _, missing := s.lib.Get(id); {
	case missing == nil:
		s.tell(w, r, recipePath(id)+"/brew", notice{Text: err.Error()})
	case errors.Is(missing, library.ErrNotFound):
		s.tell(w, r, "/", deletedNotice("That recipe was deleted, so nothing was brewed.", id))
	default:
		s.tell(w, r, "/", notice{Text: err.Error()})
	}
}

func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	before, _ := s.svc.Activity()
	writing := s.writing.Load() > 0
	s.cancelling.Add(1)
	err := s.svc.Cancel(r.Context())
	s.cancelling.Add(-1)
	after, _ := s.svc.Activity()
	switch {
	case err != nil:
		slog.Warn("a cancel was not confirmed", "reason", err)
		if after.Kind == core.KindBrew && after.Detail == err.Error() {
			break // the status says it
		}
		s.tell(w, r, "/", notice{Text: err.Error()})
		return
	case writing:
		s.tell(w, r, "/", notice{Text: "Writing to the dial was cancelled. Nothing is loaded or brewing."})
		return
	case before.Kind != core.KindBrew || before.Outcome != core.Running: // it was started at the machine
		s.tell(w, r, "/", notice{Text: "Nothing is loaded or brewing now."})
		return
	}
	send(w, r, "/")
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
	s.writing.Add(1)
	err := s.svc.PutOnDial(r.Context(), ids, owner)
	s.writing.Add(-1)
	if unknown := (*core.SlotsUnknownError)(nil); errors.As(err, &unknown) {
		chosen.Set("n", s.notices.put(notice{Text: err.Error()}))
		send(w, r, "/?"+chosen.Encode())
		return
	}
	s.outcome(w, r, err)
}

// outcome goes home, with what went wrong if anything did.
func (s *server) outcome(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		slog.Warn("the page could not do what was asked", "path", r.URL.Path, "reason", err)
		s.tell(w, r, "/", notice{Text: err.Error()})
		return
	}
	send(w, r, "/")
}

func (s *server) release(w http.ResponseWriter, r *http.Request) {
	err := s.svc.Release()
	if err == nil {
		s.awaitRelease(r)
	}
	s.outcome(w, r, err)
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
	s.outcome(w, r, s.svc.Acquire())
}

// settings changes the ones that are given and leaves the others.
func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	s.saving.Lock()
	defer s.saving.Unlock()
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
	s.outcome(w, r, s.svc.SetSettings(next))
}

func (s *server) remove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := id
	if e, err := s.lib.Get(id); err == nil {
		name = rowOf(e.Recipe).Name
	}
	switch err := s.lib.Delete(id, owner); {
	case err == nil:
		s.tell(w, r, "/", deletedNotice(name+" is deleted.", id))
	case errors.Is(err, library.ErrNotFound), errors.Is(err, library.ErrBadID):
		s.tell(w, r, "/", notice{Text: "That recipe was already deleted."})
	default:
		slog.Error("could not delete a recipe", "id", id, "error", err)
		s.tell(w, r, recipePath(id), notice{Text: cardTrouble})
	}
}

type versionView struct {
	Hash, What, Who, When string
	Current               bool
}

type historyView struct {
	ID, Name string
	Deleted  bool
	Trouble  string
	Versions []versionView
}

func (s *server) history(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	versions, err := s.lib.History(id)
	e, missing := s.lib.Get(id)
	if errors.Is(err, library.ErrBadID) || len(versions) == 0 && errors.Is(missing, library.ErrNotFound) {
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
		return
	}
	b := historyView{ID: id, Name: id, Deleted: errors.Is(missing, library.ErrNotFound)}
	if missing == nil {
		b.Name = rowOf(e.Recipe).Name
	}
	if err != nil {
		slog.Error("could not read the history", "id", id, "error", err)
		b.Trouble = "The history can’t be read. The recipe itself is not affected."
	}
	for i, v := range versions {
		what, by := "Changed", who(v.Author)
		switch verb, _, _ := strings.Cut(v.Message, " "); verb {
		case "Add":
			what = "Added"
		case "Restore":
			what = "Restored"
		case "Record":
			what, by = "Changed in the file", "" // by whom is not known
		}
		b.Versions = append(b.Versions, versionView{
			Hash: v.Hash, What: what, Who: by, When: clock(v.When, s.now()),
			// A file that needs fixing may have been edited since.
			Current: i == 0 && missing == nil && e.ParseError == "" && len(e.Problems) == 0,
		})
	}
	s.render(w, http.StatusOK, "history", page{Title: "History of " + b.Name, Notice: s.noticeOf(r), Body: b})
}

func (s *server) restore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.saving.Lock()
	err := s.lib.Restore(id, r.PostForm.Get("hash"), owner)
	s.saving.Unlock()
	invalid := (*recipe.InvalidError)(nil)
	text := ""
	switch {
	case err == nil:
		send(w, r, recipePath(id))
		return
	case errors.Is(err, library.ErrBadID):
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
		return
	case errors.Is(err, library.ErrNotFound):
		text = "That version isn’t in the history."
	case errors.As(err, &invalid):
		text = "The machine can’t take that version, so it was not restored. " + invalid.Problems[0].Message
	default:
		text = "That version couldn’t be restored."
	}
	slog.Warn("could not restore a recipe", "id", id, "error", err)
	s.tell(w, r, recipePath(id)+"/history", notice{Text: text})
}
