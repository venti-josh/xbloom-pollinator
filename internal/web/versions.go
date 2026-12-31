package web

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// What the page shows of the past: deleted recipes, old versions, and what tells
// two versions apart.

const (
	binWait = 300 * time.Millisecond // how long a page waits for the deleted recipes

	// historyTime is how long the history page reads old versions for. Each means
	// going through the whole history, which can take the Pi seconds. The next
	// visit goes on, by one at least.
	historyTime = 3 * time.Second
	maxPast     = 500 // versions remembered
)

// bin knows the deleted recipes. Reading them the first time can take the Pi more
// than ten seconds, so that is done beside the pages.
type bin struct {
	mu      sync.Mutex
	list    []library.Deletion // nil if not known
	running chan struct{}      // closed when the reading going on ends
}

// warm begins to read, unless that is going on.
func (b *bin) warm(read func() ([]library.Deletion, error)) (done chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running == nil {
		b.running = make(chan struct{})
		go func() {
			var list []library.Deletion
			defer func() {
				if p := recover(); p != nil { // it would end the program, and a brew with it
					slog.Error("could not read the deleted recipes", "panic", p, "stack", string(debug.Stack()))
					list = nil
				}
				b.mu.Lock()
				defer b.mu.Unlock()
				b.list = list
				close(b.running)
				b.running = nil
			}()
			var err error
			if list, err = read(); err != nil {
				slog.Warn("could not read the deleted recipes", "error", err)
				list = nil
			}
		}()
	}
	return b.running
}

// look returns the deleted recipes as they are now if that is quick, otherwise as
// they were when last read.
func (b *bin) look(read func() ([]library.Deletion, error)) []library.Deletion {
	limit := time.NewTimer(binWait)
	defer limit.Stop()
	select {
	case <-b.warm(read):
	case <-limit.C:
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.list
}

func water(r recipe.Recipe) int {
	ml := 0
	for _, p := range r.Pours {
		ml += p.VolumeML
	}
	return ml
}

// past is the content of old versions, which never changes.
type past struct {
	mu   sync.Mutex
	read map[string]library.Entry
}

// get returns a version, and whether it had to be read now. If it is late, only
// one that is remembered.
func (p *past) get(lib *library.Library, id, hash string, late bool) (e library.Entry, ok, now bool) {
	key := id + " " + hash
	p.mu.Lock()
	e, ok = p.read[key]
	p.mu.Unlock()
	if ok || late {
		return e, ok, false
	}
	e, err := lib.GetVersion(id, hash)
	if err != nil {
		slog.Warn("could not read an old version", "id", id, "error", err)
		return e, false, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.read == nil || len(p.read) >= maxPast {
		p.read = map[string]library.Entry{}
	}
	p.read[key] = e
	return e, true, true
}

// number is one of the values a version is known by.
type number struct {
	Text    string
	Changed bool
}

type versionView struct {
	Revision              string
	Hash, What, Who, When string
	Numbers               []number
	Also                  string // what else changed
	Current               bool
}

type historyView struct {
	ID, Name string
	Base     string
	Deleted  bool
	Trouble  string
	Versions []versionView
	Older    bool // there are some that were not read for lack of time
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
		b.Name, b.Base = rowOf(e.Recipe).Name, e.Revision
	}
	if err != nil {
		slog.Error("could not read the history", "id", id, "error", err)
		b.Trouble = "The history can’t be read. The recipe itself is not affected."
	}
	began, late := time.Now(), false
	known, unread := make([]*recipe.Recipe, len(versions)), make([]bool, len(versions))
	revisions := make([]string, len(versions))
	for i, v := range versions {
		if r.Context().Err() != nil {
			return
		}
		old, ok, now := s.past.get(s.lib, id, v.Hash, late)
		late = late || now && time.Since(began) >= s.historyTime
		if unread[i] = !ok && !now; unread[i] {
			b.Older = true
		}
		if ok && old.ParseError == "" {
			known[i], revisions[i] = &old.Recipe, old.Revision
			if b.Deleted && b.Name == id {
				b.Name = rowOf(old.Recipe).Name
			}
		}
	}
	for i, v := range versions {
		what, by := described(v)
		view := versionView{
			Hash: v.Hash, What: what, Who: by, When: clock(v.When, s.now()),
			// A file that needs fixing may have been edited since.
			Current: i == 0 && missing == nil && e.ParseError == "" && len(e.Problems) == 0,
		}
		if known[i] != nil {
			var before *recipe.Recipe
			if i+1 < len(versions) {
				before = known[i+1]
			}
			view.Numbers, view.Also = numbers(*known[i], before)
			if !slices.Contains(revisions[:i], revisions[i]) { // it is an address on the page
				view.Revision = revisions[i]
			}
			if i+1 < len(versions) && unread[i+1] {
				view.Also = "not compared yet"
			}
		}
		b.Versions = append(b.Versions, view)
	}
	s.render(w, http.StatusOK, "history", page{Title: "History of " + b.Name, Notice: s.noticeOf(r), Body: b})
}

// described says what made a version, and who if that is known.
func described(v library.Version) (what, by string) {
	switch verb, _, _ := strings.Cut(v.Message, " "); verb {
	case "Add":
		return "Added", who(v.Author)
	case "Restore":
		return "Restored", who(v.Author)
	case "Record": // the library found the file changed
		return "Changed outside this page", ""
	}
	return "Changed", who(v.Author)
}

// numbers are what a recipe is known by, marked where they differ from the
// version before, if there is one.
func numbers(r recipe.Recipe, before *recipe.Recipe) (list []number, also string) {
	now := rowOf(r)
	list = []number{{Text: now.Dose}, {Text: now.Water}, {Text: now.Grind}}
	if before == nil {
		return list, ""
	}
	then := rowOf(*before)
	for i, was := range []string{then.Dose, then.Water, then.Grind} {
		list[i].Changed = list[i].Text != was
	}
	var others []string
	if r.Name != before.Name {
		others = append(others, "name")
	}
	if r.Notes != before.Notes {
		others = append(others, "notes")
	}
	if r.RPM != before.RPM {
		others = append(others, "RPM")
	}
	if r.Cup != before.Cup {
		others = append(others, "cup")
	}
	// A change of the total says already that a pour changed, unless it can come
	// from bypass water.
	said := now.Water != then.Water && r.Bypass == before.Bypass
	pours := func(r recipe.Recipe) []recipe.Pour {
		list := slices.Clone(r.Pours)
		for i := range list {
			if said {
				list[i].VolumeML = 0
			}
		}
		return list
	}
	if !slices.Equal(pours(r), pours(*before)) {
		others = append(others, "pours")
	}
	if r.Bypass != before.Bypass {
		others = append(others, "bypass water")
	}
	if n := len(others) - 1; n > 0 {
		return list, strings.Join(others[:n], ", ") + " and " + others[n]
	}
	return list, strings.Join(others, "")
}

// differences lists what tells the saved recipe from the one that was typed.
func differences(there, here recipe.Recipe) []string {
	var list []string
	add := func(what, there, here string) {
		if there != here {
			list = append(list, fmt.Sprintf("%s: %s there, %s here", what, there, here))
		}
	}
	grams := func(g float64) string { return strconv.FormatFloat(g, 'f', -1, 64) }
	bypass := func(b recipe.Bypass) string {
		if b == (recipe.Bypass{}) {
			return "none"
		}
		return fmt.Sprintf("%d ml at %d °C", b.VolumeML, b.TempC)
	}
	add("Name", there.Name, here.Name)
	add("Dose", grams(there.DoseG)+" g", grams(here.DoseG)+" g")
	add("Grind", strconv.Itoa(there.Grind), strconv.Itoa(here.Grind))
	add("RPM", strconv.Itoa(there.RPM), strconv.Itoa(here.RPM))
	cup := func(cup string) string {
		if cup == recipe.OtherCup {
			return otherCup
		}
		return omniCup
	}
	add("Cup", cup(there.Cup), cup(here.Cup))
	add("Pours", strconv.Itoa(len(there.Pours)), strconv.Itoa(len(here.Pours)))
	for i := range min(len(there.Pours), len(here.Pours)) {
		a, b, pour := there.Pours[i], here.Pours[i], fmt.Sprintf("Pour %d ", i+1)
		add(pour+"water", fmt.Sprintf("%d ml", a.VolumeML), fmt.Sprintf("%d ml", b.VolumeML))
		add(pour+"temperature", fmt.Sprintf("%d °C", a.TempC), fmt.Sprintf("%d °C", b.TempC))
		add(pour+"pause", fmt.Sprintf("%d s", a.PauseS), fmt.Sprintf("%d s", b.PauseS))
		add(pour+"pattern", a.Pattern, b.Pattern)
		add(pour+"flow", grams(a.FlowRate)+" ml/s", grams(b.FlowRate)+" ml/s")
		add(pour+"agitate", cmp.Or(shake(a), "no"), cmp.Or(shake(b), "no"))
	}
	add("Bypass water", bypass(there.Bypass), bypass(here.Bypass))
	if there.Notes != here.Notes {
		list = append(list, "The notes differ")
	}
	return list
}

// changedBy says who made a recipe what it is now, as " by helper (agent)", or
// nothing if that is not known.
func (s *server) changedBy(now library.Entry) string {
	id := now.Recipe.ID
	versions, err := s.lib.History(id)
	if err != nil || len(versions) == 0 {
		return ""
	}
	last, ok, _ := s.past.get(s.lib, id, versions[0].Hash, false)
	_, by := described(versions[0])
	switch {
	case !ok || last.Revision != now.Revision || by == "": // the file was changed since
		return ""
	case versions[0].Author == owner:
		return " on another page"
	}
	return " by " + by
}

func (s *server) remove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := "That recipe"
	if e, err := s.lib.Get(id); err == nil {
		name = rowOf(e.Recipe).Name
	}
	err := s.lib.DeleteIf(id, r.PostForm.Get("base"), owner)
	conflict := (*library.ConflictError)(nil)
	switch {
	case err == nil:
		s.tell(w, r, "/", notice{Text: name + " is deleted.", GetBack: id})
	case errors.As(err, &conflict) && conflict.Current.Revision != "":
		s.tell(w, r, recipePath(id), notice{Text: "Nothing was deleted: this recipe was changed" + s.changedBy(conflict.Current) + " since you opened it. This is how it is now."})
	case errors.Is(err, library.ErrNotFound), conflict != nil: // a second tap
		s.tell(w, r, "/", s.gone("That recipe is deleted.", id))
	case errors.Is(err, library.ErrBadID):
		s.tell(w, r, "/", notice{Text: noRecipe})
	default:
		slog.Error("could not delete a recipe", "id", id, "error", err)
		s.tell(w, r, recipePath(id), notice{Text: cardTrouble})
	}
}

// gone is the notice about a recipe that is not there, with a way back if it was
// once.
func (s *server) gone(text, id string) notice {
	if versions, err := s.lib.History(id); err == nil && len(versions) > 0 {
		return notice{Text: text, GetBack: id}
	}
	return notice{Text: noRecipe}
}

// restore brings a version back, or without one the recipe as it was deleted.
func (s *server) restore(w http.ResponseWriter, r *http.Request) {
	id, hash, base := r.PathValue("id"), r.PostForm.Get("hash"), r.PostForm.Get("base")
	if hash == "" {
		s.getBack(w, r, id)
		return
	}
	_, err := s.lib.RestoreIf(id, hash, base, owner)
	if err == nil {
		send(w, r, recipePath(id))
		return
	}
	s.notRestored(w, r, id, err)
}

func (s *server) notRestored(w http.ResponseWriter, r *http.Request, id string, err error) {
	invalid, conflict := (*recipe.InvalidError)(nil), (*library.ConflictError)(nil)
	text := "That version couldn’t be restored."
	switch {
	case errors.Is(err, library.ErrBadID):
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
		return
	case errors.Is(err, library.ErrNotFound):
		text = "That version isn’t in the history."
	case errors.As(err, &conflict) && conflict.Current.Revision == "":
		text = "Nothing was restored: this recipe was deleted since you opened this page. Try again to bring this version back."
	case errors.As(err, &conflict):
		text = "Nothing was restored: this recipe was changed" + s.changedBy(conflict.Current) + " since you opened this page. This is its history now."
	case errors.As(err, &invalid):
		text = "The machine can’t take that version, so it was not restored. " + invalid.Problems[0].Message
	}
	slog.Warn("could not restore a recipe", "id", id, "error", err)
	s.tell(w, r, recipePath(id)+"/history", notice{Text: text})
}

func (s *server) getBack(w http.ResponseWriter, r *http.Request, id string) {
	versions, err := s.lib.History(id)
	if err == nil && len(versions) == 0 {
		err = library.ErrNotFound
	}
	if err == nil {
		_, err = s.lib.RestoreIf(id, versions[0].Hash, "", owner)
	}
	conflict, earlier := (*library.ConflictError)(nil), false
	if invalid := (*recipe.InvalidError)(nil); errors.As(err, &invalid) {
		// What the machine cannot take cannot come back. The library knows the
		// last version that can.
		if list, listed := s.lib.Deleted(); listed == nil {
			for _, d := range list {
				if d.ID == id {
					_, err = s.lib.RestoreIf(id, d.Version, "", owner)
					earlier = err == nil
				}
			}
		}
	}
	switch {
	case earlier:
		s.tell(w, r, "/", notice{Text: "An earlier version is back. The machine can’t take the last one, which is in the history.", Link: recipePath(id) + "/history", LinkText: "History"})
	case err == nil, errors.As(err, &conflict): // it is there already
		send(w, r, "/")
	default:
		s.notRestored(w, r, id, err)
	}
}
