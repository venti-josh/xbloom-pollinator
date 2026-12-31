package web

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// What programs on the network can read. Changing something is for the page and
// the MCP server: a program that posted here would pass for the owner.

type apiPour struct {
	Volume  int     `json:"volume"`
	Temp    int     `json:"temp"`
	Pattern string  `json:"pattern"`
	Agitate bool    `json:"agitate"`
	Before  bool    `json:"agitate_before,omitempty"`
	Pause   int     `json:"pause"`
	Flow    float64 `json:"flow"`
}

type apiBypass struct {
	Volume int `json:"volume"`
	Temp   int `json:"temp"`
}

type apiProblem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// apiEntry names the fields as the recipe files do.
type apiEntry struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Notes    string       `json:"notes,omitempty"`
	Dose     float64      `json:"dose"`
	Grind    int          `json:"grind"`
	RPM      int          `json:"rpm"`
	Cup      string       `json:"cup,omitempty"` // left out for the Omni dripper
	Pours    []apiPour    `json:"pours"`
	Bypass   *apiBypass   `json:"bypass,omitempty"`
	Problems []apiProblem `json:"problems,omitempty"`
	Error    string       `json:"error,omitempty"`
}

func apiEntryOf(e library.Entry) apiEntry {
	r := e.Recipe
	out := apiEntry{ID: r.ID, Name: r.Name, Notes: r.Notes, Dose: r.DoseG, Grind: r.Grind, RPM: r.RPM, Cup: r.Cup, Pours: []apiPour{}}
	for _, p := range r.Pours {
		out.Pours = append(out.Pours, apiPour{p.VolumeML, p.TempC, p.Pattern, p.Agitate, p.AgitateBefore, p.PauseS, p.FlowRate})
	}
	if b := r.Bypass; b != (recipe.Bypass{}) {
		out.Bypass = &apiBypass{b.VolumeML, b.TempC}
	}
	for _, p := range e.Problems {
		out.Problems = append(out.Problems, apiProblem(p))
	}
	if e.ParseError != "" {
		out.Error = unreadable
	}
	return out
}

func apiError(w http.ResponseWriter, status int, text string) {
	writeJSON(w, status, map[string]string{"error": text})
}

// apiFailure answers for what the library could not do.
func apiFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, library.ErrNotFound) || errors.Is(err, library.ErrBadID) {
		apiError(w, http.StatusNotFound, noRecipe)
		return
	}
	slog.Error("could not read the recipes", "error", err)
	apiError(w, http.StatusInternalServerError, "The recipes can’t be read.")
}

func (s *server) apiStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.look().view())
}

func (s *server) apiSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Settings())
}

func (s *server) apiDial(w http.ResponseWriter, _ *http.Request) {
	type slot struct {
		Slot      string            `json:"slot"`
		Known     bool              `json:"known"`
		Recipe    *apiEntry         `json:"recipe,omitempty"` // as it was written
		WrittenAt *time.Time        `json:"writtenAt,omitempty"`
		Library   core.LibraryState `json:"library,omitempty"`
	}
	d := s.svc.Dial()
	out := struct {
		Source string `json:"source"`
		Stale  bool   `json:"stale"`
		Slots  []slot `json:"slots"`
	}{Source: d.Source, Stale: d.Stale}
	for i, known := range d.Slots {
		v := slot{Slot: core.Slot(i).String(), Known: known.Known}
		if known.Known {
			e := apiEntryOf(library.Entry{Recipe: *known.Snapshot})
			v.Recipe, v.WrittenAt, v.Library = &e, &known.WrittenAt, known.Library
		}
		out.Slots = append(out.Slots, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) apiRecipes(w http.ResponseWriter, _ *http.Request) {
	entries, err := s.lib.List()
	if err != nil {
		apiFailure(w, err)
		return
	}
	out := []apiEntry{}
	for _, e := range entries {
		out = append(out, apiEntryOf(e))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) apiRecipe(w http.ResponseWriter, r *http.Request) {
	e, err := s.lib.Get(r.PathValue("id"))
	if err != nil {
		apiFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apiEntryOf(e))
}

func (s *server) apiHistory(w http.ResponseWriter, r *http.Request) {
	type version struct {
		Hash    string    `json:"hash"`
		When    time.Time `json:"when"`
		Author  string    `json:"author"`
		Message string    `json:"message"`
	}
	versions, err := s.lib.History(r.PathValue("id"))
	if err != nil {
		apiFailure(w, err)
		return
	}
	out := []version{}
	for _, v := range versions {
		out = append(out, version(v))
	}
	writeJSON(w, http.StatusOK, out)
}
