package web

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
	"github.com/venti-josh/xbloom-pollinator/internal/share"
)

// maxPours is as many as an import can bring. The machine holds 31.
const maxPours = 100

// editor is a recipe being written: what the fields hold, as it was typed, and
// what is wrong with it. The fields have the names recipe.FieldError uses.
type editor struct {
	ID       string // "" is a new recipe
	Base     string // the revision that was opened
	Key      string // of a new recipe's form; see creation
	values   map[string]string
	pours    int
	Problems []recipe.FieldError

	Message  notice
	Unsaved  bool   // it holds what was typed, not what is saved
	Imported string // from xBloom, and not saved: the name of what is to be known about it
	notes    []share.Note
	Link     string
	LinkErr  string
	Beside   besideView // its brews
}

var (
	// "bypass" is set while its row is open, also with nothing in it.
	recipeFields = []string{"name", "notes", "dose", "grind", "rpm", "cup", "bypass", "bypass.volume", "bypass.temp"}
	// "from" is the number a pour had when it was imported.
	pourFields = []string{"volume", "temp", "pattern", "agitate", "pause", "flow", "from"}
	pourField  = regexp.MustCompile(`^pours\[([0-9]{1,6})\]\.[a-z]+$`)
)

func pourName(i int, field string) string { return fmt.Sprintf("pours[%d].%s", i, field) }

func editorOf(r recipe.Recipe) *editor {
	e := &editor{values: map[string]string{"name": r.Name, "notes": r.Notes, "cup": r.Cup}, pours: len(r.Pours)}
	// A value that is missing is an empty field, not a zero to be corrected.
	set := func(name string, n, missing int) {
		if n != missing {
			e.values[name] = strconv.Itoa(n)
		}
	}
	if r.DoseG != 0 {
		e.values["dose"] = strconv.FormatFloat(r.DoseG, 'f', -1, 64)
	}
	set("grind", r.Grind, -1)
	set("rpm", r.RPM, -1)
	for i, p := range r.Pours {
		set(pourName(i, "volume"), p.VolumeML, 0)
		set(pourName(i, "temp"), p.TempC, 0)
		set(pourName(i, "pause"), p.PauseS, -1)
		e.values[pourName(i, "pattern")] = p.Pattern
		e.values[pourName(i, "agitate")] = shake(p)
		if p.FlowRate != 0 {
			flow := strconv.FormatFloat(p.FlowRate, 'f', -1, 64)
			if !strings.Contains(flow, ".") {
				flow += ".0"
			}
			e.values[pourName(i, "flow")] = flow
		}
	}
	e.pours = max(e.pours, 1)
	set("bypass.volume", r.Bypass.VolumeML, 0)
	set("bypass.temp", r.Bypass.TempC, 0)
	return e
}

// When a pour is agitated, as the editor's form says it.
const before, after, both = "before", "after", "both"

func shake(p recipe.Pour) string {
	switch {
	case p.Agitate && p.AgitateBefore:
		return both
	case p.AgitateBefore:
		return before
	case p.Agitate:
		return after
	}
	return ""
}

// typed reads the editor's form. Script can leave gaps in the pours' numbers.
func typed(id string, form url.Values) *editor {
	e := &editor{ID: id, Base: form.Get("base"), values: map[string]string{}, Imported: form.Get("imported")}
	for _, f := range recipeFields {
		e.values[f] = form.Get(f)
	}
	e.values["notes"] = strings.ReplaceAll(e.values["notes"], "\r\n", "\n")
	e.values["cup"] = recipe.CupType(e.values["cup"])
	var numbers []int
	for name := range form {
		if m := pourField.FindStringSubmatch(name); m != nil {
			if n, _ := strconv.Atoi(m[1]); !slices.Contains(numbers, n) {
				numbers = append(numbers, n)
			}
		}
	}
	slices.Sort(numbers)
	for i, n := range numbers[:min(len(numbers), maxPours)] {
		for _, f := range pourFields {
			e.values[pourName(i, f)] = form.Get(pourName(n, f))
		}
		if at := pourName(i, "agitate"); e.values[at] == "yes" { // a page from before there was a choice
			e.values[at] = after
		}
		e.pours++
	}
	e.pours = max(e.pours, 1) // there is always one to fill in
	return e
}

// recipe reads the fields. Text that is no number becomes one that Validate
// refuses.
func (e *editor) recipe() (recipe.Recipe, []recipe.FieldError) {
	notWhole := map[string]string{}
	text := func(name string) string { return strings.TrimSpace(e.values[name]) }
	whole := func(name, label string, bad int) int {
		n, err := strconv.Atoi(text(name))
		if err != nil {
			if _, err := strconv.ParseFloat(decimal(text(name)), 64); err == nil {
				notWhole[name] = label + " must be a whole number."
			}
			return bad
		}
		return n
	}
	float := func(name string) float64 {
		f, err := strconv.ParseFloat(decimal(text(name)), 64)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	r := recipe.Recipe{ID: e.ID, Name: text("name"), Notes: strings.TrimSpace(e.values["notes"]), DoseG: float("dose"), Grind: whole("grind", "Grind", -1), RPM: whole("rpm", "RPM", -1), Cup: text("cup")}
	for i := range e.pours {
		pause := 0
		if text(pourName(i, "pause")) != "" {
			pause = whole(pourName(i, "pause"), "Pause", -1)
		}
		when := text(pourName(i, "agitate"))
		r.Pours = append(r.Pours, recipe.Pour{
			VolumeML: whole(pourName(i, "volume"), "Water", 0),
			TempC:    whole(pourName(i, "temp"), "Temperature", 0),
			Pattern:  text(pourName(i, "pattern")),
			PauseS:   pause,
			FlowRate: float(pourName(i, "flow")),

			Agitate:       when == after || when == both,
			AgitateBefore: when == before || when == both,
		})
	}
	if text("bypass.volume")+text("bypass.temp") != "" {
		r.Bypass = recipe.Bypass{VolumeML: whole("bypass.volume", "Bypass water", -1), TempC: whole("bypass.temp", "Temperature", -1)}
	}
	problems := r.Validate()
	for i, p := range problems {
		if better := notWhole[p.Field]; better != "" {
			problems[i].Message = better
		}
	}
	return r, problems
}

// decimal lets a comma stand for the point.
func decimal(s string) string { return strings.Replace(s, ",", ".", 1) }

// What the template asks for.

type choice struct {
	Value, Text string
	Selected    bool
}

type field struct {
	Name, Label, Value string
	Mode               string // of the phone's keyboard
	Wrong, Focus       bool
	Choices            []choice
}

func (e *editor) field(name, label string) field {
	f := field{Name: name, Label: label, Value: e.values[name]}
	for i, p := range e.Problems {
		if p.Field == name {
			f.Wrong = true
			f.Focus = i == 0 && e.Imported == ""
		}
	}
	return f
}

func (e *editor) Text(name, label string) field { return e.field(name, label) }

func (e *editor) Number(name, label string) field {
	f := e.field(name, label)
	f.Mode = "numeric"
	return f
}

func (e *editor) choose(name, label string, choices ...choice) field {
	f := e.field(name, label)
	found := false
	for i := range choices {
		choices[i].Selected = choices[i].Value == f.Value
		found = found || choices[i].Selected
	}
	if !found {
		text := f.Value
		if text == "" {
			text = "Choose"
		}
		choices = append([]choice{{f.Value, text, true}}, choices...)
	}
	f.Choices = choices
	return f
}

func (e *editor) RPM() field {
	choices := []choice{{Value: "0", Text: "Off"}}
	for n := 60; n <= 120; n += 10 {
		choices = append(choices, choice{Value: strconv.Itoa(n), Text: strconv.Itoa(n)})
	}
	return e.choose("rpm", "RPM", choices...)
}

// The cup types as they are said to a person.
const omniCup, otherCup = "Omni dripper", "Other cup"

func (e *editor) Cup() field {
	return e.choose("cup", "Cup", choice{Value: "", Text: omniCup}, choice{Value: recipe.OtherCup, Text: otherCup})
}

// Errors are the messages for these fields.
func (e *editor) Errors(names ...string) []recipe.FieldError {
	var out []recipe.FieldError
	for _, p := range e.Problems {
		if slices.Contains(names, p.Field) {
			out = append(out, p)
		}
	}
	return out
}

// Rows is the height the notes need on a phone.
func (e *editor) Rows() int {
	rows := 0
	for _, line := range strings.Split(e.values["notes"], "\n") {
		rows += 1 + len([]rune(line))/36
	}
	return min(max(rows, 2), 24)
}

type pourView struct {
	Index, Number                               int
	Volume, Temp, Pause, Pattern, Flow, Agitate field
	Errors                                      []recipe.FieldError
	From                                        string
	Notes                                       []string // from the import
	Only                                        bool
}

func (e *editor) Pours() []pourView {
	var out []pourView
	for i := range e.pours {
		at := func(f string) string { return pourName(i, f) }
		flows := []choice{}
		for tenths := 30; tenths <= 35; tenths++ {
			flow := fmt.Sprintf("%d.%d", tenths/10, tenths%10)
			flows = append(flows, choice{Value: flow, Text: flow})
		}
		var names []string
		for _, f := range pourFields {
			names = append(names, at(f))
		}
		out = append(out, pourView{
			Index: i, Number: i + 1, Only: e.pours == 1,
			Volume: e.Number(at("volume"), "Water, ml"),
			Temp:   e.Number(at("temp"), "Temp, °C"),
			Pause:  e.Number(at("pause"), "Pause, s"),
			Pattern: e.choose(at("pattern"), "Pattern",
				choice{Value: recipe.Spiral, Text: "Spiral"}, choice{Value: recipe.Ring, Text: "Ring"}, choice{Value: recipe.Center, Text: "Center"}),
			Flow: e.choose(at("flow"), "Flow, ml/s", flows...),
			Agitate: e.choose(at("agitate"), "Agitate",
				choice{Value: "", Text: "No"}, choice{Value: before, Text: "Before"}, choice{Value: after, Text: "After"}, choice{Value: both, Text: "Both"}),
			Errors: e.Errors(names...),
			From:   e.values[at("from")],
			Notes:  e.about(e.values[at("from")]),
		})
	}
	return out
}

// Bypass reports whether the row for bypass water is open.
func (e *editor) Bypass() bool {
	return e.values["bypass"]+e.values["bypass.volume"]+e.values["bypass.temp"] != ""
}

// NoBrew says why the recipe, as it is saved, cannot be brewed yet.
func (e *editor) NoBrew() string {
	r, problems := e.recipe()
	if len(problems) > 0 {
		return ""
	}
	return r.NoBrew()
}

// about returns what the import had to say about the pour that had this number
// then, or about none with "0". What makes xBloom's version differ for good is in
// the recipe's notes.
func (e *editor) about(pour string) []string {
	var out []string
	for _, n := range e.notes {
		if !n.Differs && strconv.Itoa(n.Pour) == pour {
			out = append(out, n.Text)
		}
	}
	return out
}

// Total is the water and the ratio, which follow from the other fields.
func (e *editor) Total() string {
	r, _ := e.recipe()
	ml := 0
	for _, p := range r.Pours {
		ml += max(p.VolumeML, 0)
	}
	total := fmt.Sprintf("%d ml", ml)
	if r.DoseG > 0 && ml > 0 {
		total += " · ratio 1:" + strings.TrimSuffix(fmt.Sprintf("%.1f", float64(ml)/r.DoseG), ".0")
	}
	if r.Bypass.VolumeML > 0 { // which the ratio does not count
		total += fmt.Sprintf(" · + %d ml bypass", r.Bypass.VolumeML)
	}
	return total
}

func (s *server) showEditor(w http.ResponseWriter, r *http.Request, draft *editor) {
	copied := *draft // which another request may be reading
	e := &copied
	title := "New recipe"
	if e.ID != "" {
		title = "Edit recipe"
	}
	n := s.noticeOf(r)
	if e.Message.Text != "" {
		n = e.Message
	}
	if e.ID == "" {
		e.Key = rand.Text()
	} else {
		e.Beside = s.beside(e.ID)
	}
	if e.Imported != "" {
		var there bool
		e.notes, there = s.imports.get(e.Imported)
		differs := func(n share.Note) bool { return n.Differs }
		const see = "The notes say what differs from xBloom’s version."
		n.Items = append(n.Items, e.about("0")...)
		switch {
		case !there: // a restart, most likely
			e.Imported = "" // so that the page has Import again
			n.Text = strings.TrimSpace(n.Text + " The warnings from the import are gone. Import the recipe again to see them.")
		case n.Text != "":
		case len(n.Items) > 0:
			n.Text = "Not saved yet. Check these first"
			if slices.ContainsFunc(e.notes, differs) {
				n.Items = append(n.Items, see)
			}
		default:
			n.Text = "Not saved yet."
			if len(e.Problems) > 0 || slices.ContainsFunc(e.notes, func(n share.Note) bool { return !n.Differs }) {
				n.Text += " Check what is marked below."
			}
			if slices.ContainsFunc(e.notes, differs) {
				n.Text += " " + see
			}
		}
	}
	s.render(w, http.StatusOK, "editor", page{Title: title, Notice: n, Editing: true, Body: e})
}

// draft returns the one the address names. If it is forgotten, it says so on
// fresh.
func (s *server) draft(r *http.Request, id string, fresh func() (*editor, bool)) (*editor, bool) {
	name := r.URL.Query().Get("draft")
	if e, ok := s.drafts.get(name); ok && e.ID == id {
		return e, true
	}
	e, ok := fresh()
	if ok && name != "" {
		e.Message = notice{Text: "What you typed is no longer here. This is the recipe as it is saved."}
		if id == "" {
			e.Message.Text = "What you typed is no longer here."
		}
	}
	return e, ok
}

// blank is where a new recipe begins: an ordinary cup, 1:16.
func blank() *editor {
	return editorOf(recipe.Recipe{DoseG: 15, Grind: 60, RPM: 120, Pours: []recipe.Pour{
		{VolumeML: 45, TempC: 93, Pattern: recipe.Spiral, Agitate: true, PauseS: 30, FlowRate: 3},
		{VolumeML: 195, TempC: 93, Pattern: recipe.Spiral, FlowRate: 3},
	}})
}

func (s *server) newRecipe(w http.ResponseWriter, r *http.Request) {
	e, ok := s.draft(r, "", func() (*editor, bool) {
		if from := r.URL.Query().Get("from"); from != "" {
			found, ok := s.find(w, from)
			if !ok {
				return nil, false
			}
			copied := editorOf(found.Recipe)
			copied.values["name"] = strings.TrimSpace(found.Recipe.Name + " copy")
			copied.Problems = found.Problems
			return copied, true
		}
		return blank(), true
	})
	if ok {
		s.showEditor(w, r, e)
	}
}

func (s *server) editRecipe(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	e, ok := s.draft(r, id, func() (*editor, bool) {
		found, ok := s.find(w, id)
		if !ok {
			return nil, false
		}
		if found.ParseError != "" {
			s.render(w, http.StatusOK, "broken", page{Title: id, Notice: s.noticeOf(r), Body: broken{id, found.Revision, found.ParseError}})
			return nil, false
		}
		e := editorOf(found.Recipe)
		e.ID, e.Base, e.Problems = id, found.Revision, found.Problems
		return e, true
	})
	if ok {
		s.showEditor(w, r, e)
	}
}

// broken is a file that does not hold a recipe.
type broken struct{ ID, Base, Why string }

// open sends the browser to the editor with what was typed.
func (s *server) open(w http.ResponseWriter, r *http.Request, e *editor) {
	e.Unsaved = true
	to := "/recipes/new"
	if e.ID != "" {
		to = recipePath(e.ID)
	}
	send(w, r, to+"?draft="+s.drafts.put(e))
}

func (s *server) save(w http.ResponseWriter, r *http.Request) {
	e := typed(r.PathValue("id"), r.PostForm)
	// The buttons for pours, which script takes over where it runs.
	switch do, at, _ := strings.Cut(r.PostForm.Get("do"), ":"); do {
	case "add":
		e.addPour()
		s.open(w, r, e)
		return
	case "remove":
		e.removePour(at)
		s.open(w, r, e)
		return
	case "bypass":
		e.values["bypass"] = "open"
		s.open(w, r, e)
		return
	case "nobypass":
		for _, f := range []string{"bypass", "bypass.volume", "bypass.temp"} {
			delete(e.values, f)
		}
		s.open(w, r, e)
		return
	}
	next, problems := e.recipe()
	if len(problems) > 0 {
		e.Problems, e.Message = problems, notice{Text: "Nothing was saved. Correct what is marked."}
		s.open(w, r, e)
		return
	}

	base := e.Base
	var c *creation
	if key := r.PostForm.Get("key"); e.ID == "" && key != "" {
		c, _ = s.created.claim(key, &creation{})
		c.mu.Lock() // a second tap waits for the first
		defer c.mu.Unlock()
		if c.saved.Revision != "" {
			next.ID, base = c.saved.Recipe.ID, c.saved.Revision
		}
	}
	saved, err := s.lib.SaveIf(next, base, owner)
	conflict := (*library.ConflictError)(nil)
	switch {
	case err == nil:
		if c != nil {
			c.saved = saved
		}
		send(w, r, "/")
	case errors.Is(err, library.ErrNotFound), errors.As(err, &conflict) && conflict.Current.Revision == "":
		s.saveDeleted(w, r, e)
	case conflict != nil:
		e.ID, e.Base = conflict.ID, conflict.Current.Revision
		e.Message = notice{Text: "Nothing was saved: this recipe was changed" + s.changedBy(conflict.Current) + " while you were editing. Save again to replace that version, which stays in the history."}
		if conflict.Current.ParseError == "" {
			e.Message.Items = differences(conflict.Current.Recipe, next)
		}
		s.open(w, r, e)
	case errors.Is(err, library.ErrBadID):
		s.message(w, http.StatusNotFound, notice{Text: noRecipe})
	default: // also if what is there now cannot be read
		slog.Error("could not save a recipe", "id", e.ID, "error", err)
		e.Message = notice{Text: cardTrouble}
		s.open(w, r, e)
	}
}

// creation is what became of a new recipe's form. Sent again, by a double tap or
// after an answer that was lost, it saves to the same recipe and not to another.
type creation struct {
	mu    sync.Mutex
	saved library.Entry
}

// saveDeleted keeps what was typed for a recipe that is gone as a new one.
func (s *server) saveDeleted(w http.ResponseWriter, r *http.Request, e *editor) {
	e.ID, e.Base = "", ""
	e.Message = notice{Text: "Nothing was saved: this recipe was deleted while you were editing. Save again to keep it as a new one."}
	s.open(w, r, e)
}

func (e *editor) addPour() {
	if e.pours >= maxPours {
		return
	}
	for _, f := range pourFields {
		e.values[pourName(e.pours, f)] = e.values[pourName(e.pours-1, f)]
	}
	delete(e.values, pourName(e.pours, "from"))
	e.pours++
}

func (e *editor) removePour(at string) {
	i, err := strconv.Atoi(at)
	if err != nil || i < 0 || i >= e.pours || e.pours == 1 {
		return
	}
	e.pours--
	for ; i < e.pours; i++ {
		for _, f := range pourFields {
			e.values[pourName(i, f)] = e.values[pourName(i+1, f)]
		}
	}
}

// importRecipe opens the editor with a shared recipe. Nothing is saved.
func (s *server) importRecipe(w http.ResponseWriter, r *http.Request) {
	text := r.PostForm.Get("link")
	got, notes, err := share.FetchNotes(r.Context(), text, s.client)
	if err != nil {
		e := blank()
		e.Link, e.LinkErr = text, err.Error()
		s.open(w, r, e)
		return
	}
	// The coffee will differ from xBloom's even when all is corrected, and only
	// that is worth keeping with the recipe.
	var keep []string
	for _, n := range notes {
		if n.Differs {
			keep = append(keep, n.Text)
		}
	}
	got.Notes = strings.Join(keep, "\n")
	e := editorOf(got)
	for i := range got.Pours {
		e.values[pourName(i, "from")] = strconv.Itoa(i + 1)
	}
	e.Imported, e.Problems = s.imports.put(notes), got.Validate()
	s.open(w, r, e)
}
