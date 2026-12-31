package web

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

const (
	brewsShown  = 50 // on a page of the list
	brewsBeside = 10 // on the page of a recipe
)

func brewPath(id string) string { return "/brews/" + url.PathEscape(id) }

// brewRow is a brew in a list.
type brewRow struct {
	ID, When, Name string
	Water          string
	Outcome        string // if it did not simply finish
	Rating         int
	// On the page of its recipe.
	Numbers []number
	Also    string
	Note    string
}

type brewsView struct {
	Rows       []brewRow
	Unreadable []string
	Trouble    string
	Of, OfID   string // the recipe, if only its brews are listed
	Older      string // the ID to go on from
}

func grams(g float64) string { return strconv.FormatFloat(math.Round(g), 'f', 0, 64) + " g" }

func (s *server) brewRowOf(b brewlog.Record) brewRow {
	row := brewRow{ID: b.ID, When: clock(b.Started, s.now()), Name: brewName(b), Water: grams(b.Derived.WaterG), Rating: b.Verdict.Rating}
	switch b.Outcome {
	case brewlog.Finished:
	case brewlog.Running:
		row.Outcome = "Brewing now"
	case brewlog.Cancelled:
		row.Outcome = "Cancelled"
	case brewlog.Failed:
		row.Outcome = "Machine error"
	default:
		row.Outcome = "Incomplete"
	}
	return row
}

func brewName(b brewlog.Record) string {
	switch {
	case b.Recipe != nil:
		return rowOf(*b.Recipe).Name
	case b.By == brewlog.AtMachine:
		return "Started at the machine"
	}
	return "Recipe not known"
}

func (s *server) listBrews(w http.ResponseWriter, r *http.Request) {
	list, unreadable, err := s.log.List()
	b := brewsView{OfID: r.URL.Query().Get("recipe")}
	if err != nil {
		slog.Error("could not read the brews", "error", err)
		b.Trouble = "The brews can’t be read from the memory card."
	} else if problem := s.log.Problem(); problem != nil {
		b.Trouble = problem.Error()
	}
	if b.OfID == "" {
		b.Unreadable = unreadable
	} else {
		list = brewsOf(list, b.OfID)
		b.Of = b.OfID
		if e, err := s.lib.Get(b.OfID); err == nil {
			b.Of = rowOf(e.Recipe).Name
		} else if len(list) > 0 {
			b.Of = brewName(list[0])
		}
	}
	if before := r.URL.Query().Get("before"); before != "" {
		if i := slices.IndexFunc(list, func(b brewlog.Record) bool { return b.ID == before }); i >= 0 {
			list = list[i+1:]
		}
	}
	if len(list) > brewsShown {
		b.Older = list[brewsShown-1].ID
	}
	if b.Of != "" {
		b.Rows = s.ofRecipe(list, brewsShown)
	} else {
		for _, v := range list[:min(len(list), brewsShown)] {
			b.Rows = append(b.Rows, s.brewRowOf(v))
		}
	}
	title := "Brews"
	if b.Of != "" {
		title = "Brews of " + b.Of
	}
	s.render(w, http.StatusOK, "brews", page{Title: title, Notice: s.noticeOf(r), Status: s.look().view(), Home: b.Of == "", Card: b.Of == "", Body: b})
}

func brewsOf(list []brewlog.Record, recipeID string) []brewlog.Record {
	return slices.DeleteFunc(list, func(b brewlog.Record) bool { return b.Recipe == nil || b.Recipe.ID != recipeID })
}

// besideView is what the page of a recipe says about its brews.
type besideView struct {
	Rows []brewRow
	All  int // how many there are, if that is more
}

func (s *server) beside(recipeID string) besideView {
	all, _, err := s.log.List()
	if err != nil {
		slog.Error("could not read the brews", "error", err)
	}
	all = brewsOf(all, recipeID)
	v := besideView{Rows: s.ofRecipe(all, brewsBeside)}
	if len(all) > brewsBeside {
		v.All = len(all)
	}
	return v
}

// ofRecipe is the first brews of one recipe, with what was changed since the one
// before.
func (s *server) ofRecipe(all []brewlog.Record, most int) (rows []brewRow) {
	for i, b := range all[:min(len(all), most)] {
		row := s.brewRowOf(b)
		var before *recipe.Recipe
		if i+1 < len(all) {
			before = all[i+1].Recipe
		}
		row.Numbers, row.Also = numbers(*b.Recipe, before)
		row.Note = b.Verdict.Note
		rows = append(rows, row)
	}
	return rows
}

// brewNow goes to the brew that runs, or to the last one.
func (s *server) brewNow(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.log.Running(); ok {
		http.Redirect(w, r, brewPath(b.ID), http.StatusSeeOther)
		return
	}
	if list, _, _ := s.log.List(); len(list) > 0 {
		http.Redirect(w, r, brewPath(list[0].ID), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/brews", http.StatusSeeOther)
}

type fact struct{ Name, Value string }

type dialName struct{ Letter, Name string }

// pourRow is a pour as it was planned, and as it was measured.
type pourRow struct {
	Name                string // its number, or that it is bypass water
	PlannedWater, Water string
	PlannedPause, Pause string
}

type brewView struct {
	ID, Name     string
	About        []string
	Recipe       string // where the version that was brewed is, or ""
	Changed      bool   // the recipe is another one now
	Outcome      string // a sentence, if it did not simply finish
	Running      bool
	Asking       bool // whether to delete it
	Facts        []fact
	Dials        []dialName
	Chart        *chart
	Planned      bool
	Pauses       bool // whether there is any
	Pours        []pourRow
	PlannedTotal string
	Total        string
	Differ, Part string
	Verdict      brewlog.Verdict
	Ratings      []int
	Rows         int
}

func (s *server) showBrew(w http.ResponseWriter, r *http.Request) {
	b, err := s.log.Get(r.PathValue("id"))
	switch {
	case errors.Is(err, brewlog.ErrNotFound):
		s.message(w, http.StatusNotFound, notice{Text: err.Error(), Link: "/brews", LinkText: "Brews"})
		return
	case err != nil:
		slog.Error("could not read a brew", "error", err)
		s.message(w, http.StatusInternalServerError, notice{Text: brewlog.ErrUnreadable.Error(), Link: "/brews", LinkText: "Brews"})
		return
	}
	v := s.brewViewOf(b)
	v.Asking = !v.Running && r.URL.Query().Has("delete")
	s.render(w, http.StatusOK, "brew", page{Title: v.Name + ", " + clock(b.Started, s.now()), Notice: s.noticeOf(r), Body: v})
}

func (s *server) brewViewOf(b brewlog.Record) brewView {
	v := brewView{ID: b.ID, Name: brewName(b), Running: b.Outcome == brewlog.Running, Chart: chartOf(b.Samples), Verdict: b.Verdict, Ratings: []int{1, 2, 3, 4, 5}}
	about := []string{clock(b.Started, s.now())}
	switch {
	case b.By == brewlog.AtMachine && b.Recipe != nil:
		about = append(about, "started at the machine")
	case b.By != "" && b.By != brewlog.AtMachine:
		about = append(about, "started by "+who(b.By))
	}
	if b.Imported {
		about = append(about, "imported")
	}
	v.About = about
	v.Outcome = outcomeWords(b)
	if b.Recipe != nil {
		v.Recipe, v.Changed = recipePath(b.Recipe.ID), true
		if e, err := s.lib.Get(b.Recipe.ID); err == nil && (e.Revision == b.Revision || e.ParseError == "" && slices.Equal(e.Recipe.YAML(), b.Recipe.YAML())) {
			v.Changed = false
		} else {
			v.Recipe += "/history#v" + b.Revision
		}
		now := rowOf(*b.Recipe)
		v.Facts = append(v.Facts, fact{"Coffee", now.Dose}, fact{"Grind", now.GrindSize})
	}
	if b.Derived.FirstWaterMS != nil {
		v.Facts = append(v.Facts, fact{"First water after", span(*b.Derived.FirstWaterMS)})
	}
	if !b.Ended.IsZero() {
		lasted := "Ran for"
		switch b.Outcome {
		case brewlog.Finished:
			lasted = "Whole brew"
		case brewlog.Incomplete:
			lasted = "Seen for"
		}
		v.Facts = append(v.Facts, fact{lasted, span(b.Ended.Sub(b.Started).Milliseconds())})
	}
	if v.Chart == nil { // which says it
		v.Facts = append(v.Facts, fact{"In the cup", grams(b.Derived.CupG)})
	}
	for _, d := range b.Dials {
		v.Dials = append(v.Dials, dialName{d.Dial, rowOf(d.Recipe).Name})
	}
	v.pours(b)
	for _, line := range strings.Split(b.Verdict.Note, "\n") {
		v.Rows += 1 + len([]rune(line))/36
	}
	v.Rows = min(max(v.Rows, 2), 24)
	return v
}

func outcomeWords(b brewlog.Record) string {
	text := ""
	switch b.Outcome {
	case brewlog.Finished, brewlog.Running: // the bar says that it runs
		return ""
	case brewlog.Cancelled:
		text = "Cancelled."
	case brewlog.Failed:
		switch b.ErrorCode {
		case 0x0C:
			text = "The machine ran out of water."
		case 0x0F:
			text = "The machine ran out of beans."
		default:
			text = fmt.Sprintf("The machine reported a problem (%#02x).", b.ErrorCode)
		}
	default:
		text = "Incomplete."
	}
	return strings.TrimSpace(text + " " + b.Reason)
}

func (v *brewView) pours(b brewlog.Record) {
	found := b.Derived.Pours
	var planned []recipe.Pour
	bypass := 0
	if b.Recipe != nil {
		planned, v.Planned, bypass = slices.Clone(b.Recipe.Pours), true, b.Recipe.Bypass.VolumeML
		v.PlannedTotal = strconv.Itoa(water(*b.Recipe) + bypass)
	}
	// Bypass water comes after the pours. Whether the machine weighs it is not known,
	// so it may be missing from what was found.
	last := len(planned)
	if bypass > 0 {
		planned = append(planned, recipe.Pour{VolumeML: bypass})
	}
	sum := 0.0 // of the pours; each is rounded so that they add up to the total
	for i := range max(len(found), len(planned)) {
		row := pourRow{Name: strconv.Itoa(i + 1)}
		if bypass > 0 && i == last {
			row.Name = "Bypass"
		}
		if i < len(planned) {
			row.PlannedWater = strconv.Itoa(planned[i].VolumeML)
			if i < last-1 {
				row.PlannedPause = strconv.Itoa(planned[i].PauseS)
			}
		}
		if i < len(found) {
			p := found[i]
			row.Water = strconv.FormatFloat(math.Round(sum+p.Grams)-math.Round(sum), 'f', 0, 64)
			sum += p.Grams
			if p.Partial {
				row.Water += "+"
				v.Part = "+ means that only a part of this pour was seen."
			}
			if p.PauseMS != nil {
				row.Pause = strconv.FormatInt((*p.PauseMS+500)/1000, 10)
			}
		}
		v.Pauses = v.Pauses || row.PlannedPause != "" || row.Pause != ""
		v.Pours = append(v.Pours, row)
	}
	v.Total = strconv.FormatFloat(math.Round(b.Derived.WaterG), 'f', 0, 64)
	if b.Derived.MissedG >= 1 {
		v.Part = strings.TrimSpace(v.Part + " " + grams(b.Derived.MissedG) + " ran while the Pi heard nothing, and are only in the total.")
	}
	whole := b.Outcome == brewlog.Finished || b.Outcome == brewlog.Incomplete // else there are fewer, and it is said why
	if v.Planned && whole && len(found) != last && len(found) != len(planned) {
		v.Differ = fmt.Sprintf("The recipe has %s, and %d %s found. They may not line up.", count(last, "pour"), len(found), map[bool]string{true: "was", false: "were"}[len(found) == 1])
	}
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

// verdict saves the note and the rating. A tap on a rating sends the note along, so
// that what was typed is not lost; one on the rating there is takes it away.
func (s *server) verdict(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var note *string
	if r.PostForm.Has("note") {
		text := noteIn(r, "note")
		if !r.PostForm.Has("was") || text != noteIn(r, "was") { // else an agent may have written one since
			note = &text
		}
	}
	var rating *int
	if text := r.PostForm.Get("rating"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil {
			n = -1 // which the log refuses
		}
		rating = &n
	}
	_, err := s.log.SetVerdict(id, note, rating)
	s.logged(w, r, brewPath(id), brewPath(id), err)
}

func noteIn(r *http.Request, field string) string {
	return strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get(field), "\r\n", "\n"))
}

func (s *server) deleteBrew(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.PostForm.Get("confirmed") != "yes" {
		send(w, r, brewPath(id)+"?delete")
		return
	}
	s.logged(w, r, "/brews", brewPath(id), s.log.Delete(id))
}

// logged goes on to a page after a change of a record, or to another one with what
// went wrong.
func (s *server) logged(w http.ResponseWriter, r *http.Request, done, failed string, err error) {
	switch {
	case err == nil:
		send(w, r, done)
	case errors.Is(err, brewlog.ErrNotFound):
		s.tell(w, r, "/brews", notice{Text: "That brew was deleted."})
	case errors.Is(err, brewlog.ErrRunning), errors.Is(err, brewlog.ErrBadVerdict):
		s.tell(w, r, failed, notice{Text: err.Error()})
	default:
		slog.Error("could not change the record of a brew", "error", err)
		s.tell(w, r, failed, notice{Text: cardTrouble})
	}
}
