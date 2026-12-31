package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// record keeps a brew of this recipe that poured the given grams, with 10 s
// between the pours.
func (r *rig) record(at time.Time, id string, change func(*brewlog.Record), pours ...float64) brewlog.Record {
	r.Helper()
	b := brewlog.Record{Started: at, Ended: at.Add(4 * time.Minute), By: brewlog.Owner, Outcome: brewlog.Finished}
	if id != "" {
		e, err := r.lib.Get(id)
		must(r.T, err)
		b.Recipe, b.Revision = &e.Recipe, e.Revision
	}
	ms, water := int64(0), 0.0
	still := func(seconds int) {
		for range seconds * 10 {
			b.Samples.Water = append(b.Samples.Water, brewlog.Reading{MS: ms, G: water})
			ms += 100
		}
	}
	still(30)
	for _, grams := range pours {
		for ran := 0.0; ran < grams-0.01; ran += 0.25 {
			water += 0.25
			still(0)
			b.Samples.Water = append(b.Samples.Water, brewlog.Reading{MS: ms, G: water})
			ms += 100
		}
		still(10)
	}
	b.Samples.Cup = []brewlog.Reading{{MS: 0, G: 0}, {MS: ms, G: max(water-30, 0)}}
	b.Derived = brewlog.Derive(b.Samples, false)
	if change != nil {
		change(&b)
	}
	b, err := r.log.Create(b)
	must(r.T, err)
	return b
}

func TestBrewsList(t *testing.T) {
	site(t, func(r *rig) {
		r.wantWords(r.get("/brews"), "No brews yet")
		r.record(began.Add(-48*time.Hour), "one", func(b *brewlog.Record) { b.Verdict.Rating = 4 }, 50, 190)
		r.record(began.Add(-time.Hour), "two", func(b *brewlog.Record) { b.Outcome = brewlog.Cancelled }, 50)
		r.record(began.Add(-24*time.Hour), "", func(b *brewlog.Record) { b.By = brewlog.AtMachine }, 60)
		page := r.get("/brews")
		text := words(page)
		at := -1
		for _, want := range []string{"two 07:00 50 g water Cancelled", "Started at the machine 31 Dec 2025, 08:00 60 g water", "one 30 Dec 2025, 08:00 240 g water Rating ★ 4"} {
			i := strings.Index(text, want)
			if i <= at {
				t.Errorf("%q is not there, or not in its place: %s", want, text)
			}
			at = i
		}
		if strings.Contains(text, "Finished") {
			t.Error("the list says of a brew that it is finished, which goes without saying")
		}
		if !strings.Contains(r.get("/"), `href="/brews"`) {
			t.Error("the first page has no way to the brews")
		}
	})
}

func TestBrewsListGoesOn(t *testing.T) {
	site(t, func(r *rig) {
		for i := range brewsShown + 2 {
			r.record(began.Add(-time.Duration(i+1)*time.Hour), "one", nil, 20)
		}
		page := r.get("/brews")
		if n := strings.Count(page, `class="name" href="/brews/`); n != brewsShown {
			t.Errorf("%d rows", n)
		}
		_, after, _ := strings.Cut(page, `class="button" href="/brews?before=`)
		id, _, _ := strings.Cut(after, `"`)
		next := r.get("/brews?before=" + id)
		if n := strings.Count(next, `class="name" href="/brews/`); n != 2 || strings.Contains(next, "Older brews") {
			t.Errorf("%d rows on the second page", n)
		}
	})
}

func TestBrewsNamesAFileItCannotRead(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		must(t, os.WriteFile(filepath.Join(filepath.Dir(r.dir), "brews", "2025-01-01-080000.json"), []byte("{"), 0o600))
		r.wantWords(r.get("/brews"), "one", "2025-01-01-080000.json")
		r.wantNotice(r.getStatus("/brews/2025-01-01-080000", 500))
		r.wantNotice(r.getStatus("/brews/2024-01-01-080000", 404))
		r.wantNotice(r.getStatus("/brews/state", 404))
		r.get("/brews/" + b.ID)
	})
}

func TestBrewPlannedBesideMeasured(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		page := r.get("/brews/" + b.ID)
		r.wantWords(page, "07:00 started by you Recipe", "Coffee 15 g", "Grind 60", "First water after 0:30", "Whole brew 4:00",
			"1 50 50 45 10", "2 190 190", "Total 240 240")
		r.wantNoWords(page, "may not line up", "Incomplete")
		if !strings.Contains(page, `href="/recipes/one"`) || !strings.Contains(page, `<path class="water" d="M`) {
			t.Error("the link to the recipe or the chart is missing")
		}
		if strings.Contains(page, "style=") {
			t.Error("the browser refuses inline styles")
		}
	})
}

func TestBrewWithOtherPoursThanPlanned(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 240)
		r.wantWords(r.get("/brews/"+b.ID), "The recipe has 2 pours, and 1 was found.", "1 50 240 45", "2 190")
	})
}

func TestBrewOfOnePour(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", func(b *brewlog.Record) {
			b.Recipe.Pours = b.Recipe.Pours[:1]
			b.Recipe.Pours[0].VolumeML = 240
		}, 240)
		page := r.get("/brews/" + b.ID)
		r.wantWords(page, "1 240 240", "Total 240 240")
		r.wantNoWords(page, "Pause", "may not line up")
	})
}

func TestBrewWithBypassWater(t *testing.T) {
	site(t, func(r *rig) {
		add := func(b *brewlog.Record) { b.Recipe.Bypass = recipe.Bypass{VolumeML: 20, TempC: 85} }
		weighed := r.record(began.Add(-time.Hour), "one", add, 50, 190, 20)
		page := r.get("/brews/" + weighed.ID)
		r.wantWords(page, "2 190 190 10 Bypass 20 20 Total 260 260")
		r.wantNoWords(page, "may not line up")
		not := r.record(began.Add(-2*time.Hour), "one", add, 50, 190)
		page = r.get("/brews/" + not.ID)
		r.wantWords(page, "2 190 190 Bypass 20 Total 260 240")
		r.wantNoWords(page, "may not line up")
	})
}

func TestBrewSeenInPart(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "", func(b *brewlog.Record) {
			b.Outcome, b.Reason, b.By = brewlog.Incomplete, "The link was lost.", ""
			b.Derived = brewlog.Derived{WaterG: 150, MissedG: 62, Pours: []brewlog.Pour{{Grams: 88, Partial: true}}}
		}, 88)
		page := r.get("/brews/" + b.ID)
		r.wantWords(page, "Recipe not known", "Incomplete. The link was lost.", "88+", "62 g ran while the Pi heard nothing", "Total 150")
		r.wantNoWords(page, "Planned")
	})
}

func TestBrewAtTheMachineNamesTheDials(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "", func(b *brewlog.Record) {
			b.By = brewlog.AtMachine
			b.Dials = []brewlog.Dial{{Dial: "A", Recipe: testRecipe("Mild")}, {Dial: "C", Recipe: testRecipe("Strong")}}
		}, 50)
		r.wantWords(r.get("/brews/"+b.ID), "Started at the machine", "doesn’t say which dial", "A Mild C Strong")
	})
}

func TestBrewOfAnOlderVersion(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		form := r.opened("one")
		form.Set("grind", "55")
		r.post("/recipes/one", form)
		page := r.get("/brews/" + b.ID)
		r.wantWords(page, "Grind 60", "The recipe as it was")
		if want := `href="/recipes/one/history#v` + b.Revision + `"`; !strings.Contains(page, want) {
			t.Errorf("no %s", want)
		}
		if !strings.Contains(r.get("/recipes/one/history"), `id="v`+b.Revision+`"`) {
			t.Error("the history has no such place")
		}
	})
}

func TestBrewVerdict(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		at := "/brews/" + b.ID
		page := r.follow(at+"/verdict", url.Values{"note": {"Less sour.\r\n<b>Finer</b>\n"}, "rating": {"4"}})
		if !strings.Contains(page, "Less sour.\n&lt;b&gt;Finer&lt;/b&gt;</textarea>") || !strings.Contains(page, `value="0" aria-label="4 of 5, remove the rating" aria-pressed="true"`) {
			t.Error("the page does not show the note and the rating")
		}
		page = r.follow(at+"/verdict", url.Values{"note": {"Less sour."}}) // Save note
		got, err := r.log.Get(b.ID)
		must(t, err)
		if got.Verdict != (brewlog.Verdict{Note: "Less sour.", Rating: 4}) {
			t.Errorf("verdict = %+v", got.Verdict)
		}
		r.wantNotice(r.follow(at+"/verdict", url.Values{"rating": {"9"}}))
		r.follow(at+"/verdict", url.Values{"rating": {"0"}})
		if got, _ = r.log.Get(b.ID); got.Verdict != (brewlog.Verdict{Note: "Less sour."}) {
			t.Errorf("verdict = %+v", got.Verdict)
		}
	})
}

// An agent wrote a note after the page was opened.
func TestBrewRatingLeavesANoteItNeverSaw(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		note := "From the agent."
		_, err := r.log.SetVerdict(b.ID, &note, nil)
		must(t, err)
		r.follow("/brews/"+b.ID+"/verdict", url.Values{"was": {""}, "note": {""}, "rating": {"4"}})
		if got, _ := r.log.Get(b.ID); got.Verdict != (brewlog.Verdict{Note: note, Rating: 4}) {
			t.Errorf("verdict = %+v", got.Verdict)
		}
	})
}

func TestBrewPoursAddUp(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", func(b *brewlog.Record) {
			b.Derived.Pours = []brewlog.Pour{{Grams: 53.9}, {Grams: 17.5}}
			b.Derived.WaterG = 71.4
		}, 50, 20)
		r.wantWords(r.get("/brews/"+b.ID), "1 50 54 45", "2 190 17", "Total 240 71")
	})
}

func TestAllBrewsOfARecipe(t *testing.T) {
	site(t, func(r *rig) {
		r.record(began.Add(-2*time.Hour), "one", func(b *brewlog.Record) { b.Verdict.Note = "Sour." }, 50, 190)
		r.record(began.Add(-time.Hour), "two", nil, 50)
		page := r.get("/brews?recipe=one")
		r.wantWords(page, "06:00 15 g, 240 ml, grind 60 Sour.")
		if n := strings.Count(page, `class="name" href="/brews/`); n != 1 {
			t.Errorf("%d rows", n)
		}
	})
}

func TestBrewDeleteAsksFirst(t *testing.T) {
	site(t, func(r *rig) {
		b := r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		at := "/brews/" + b.ID
		r.wantNoWords(r.get(at), "can’t be brought back")
		r.wantWords(r.get(at+"?delete"), "can’t be brought back")
		r.wantWords(r.follow(at+"/delete", url.Values{}), "can’t be brought back")
		r.get(at)
		r.wantWords(r.follow(at+"/delete", url.Values{"confirmed": {"yes"}}), "No brews yet")
		r.getStatus(at, 404)
		r.wantWords(r.follow(at+"/delete", url.Values{"confirmed": {"yes"}}), "That brew was deleted.")
	})
}

func TestRecipeListsItsBrews(t *testing.T) {
	site(t, func(r *rig) {
		r.wantNoWords(r.get("/recipes/one"), "Brews")
		r.record(began.Add(-48*time.Hour), "one", func(b *brewlog.Record) { b.Verdict = brewlog.Verdict{Note: "Sour.", Rating: 2} }, 50, 190)
		r.record(began.Add(-24*time.Hour), "two", nil, 50)
		form := r.opened("one")
		form.Set("grind", "55")
		form.Set("rpm", "90")
		r.post("/recipes/one", form)
		r.record(began.Add(-time.Hour), "one", nil, 50, 190)
		page := r.get("/recipes/one")
		r.wantWords(page, "Brews 07:00 15 g, 240 ml, Changed: grind 55 Changed: RPM", "30 Dec 2025, 08:00 15 g, 240 ml, grind 60 Sour. Rating ★ 2")
		if !strings.Contains(page, "grind 55</b>") {
			t.Error("what changed is not marked")
		}
		if n := strings.Count(page, `class="name" href="/brews/`); n != 2 {
			t.Errorf("%d brews", n)
		}
	})
}

func TestTheRunningBrew(t *testing.T) {
	site(t, func(r *rig) {
		if to := r.redirect("/brews/now"); to != "/brews" {
			t.Errorf("without any: %q", to)
		}
		r.wantNoWords(r.get("/"), "See this brew")
		b := r.record(began, "one", func(b *brewlog.Record) { b.Outcome, b.Ended = brewlog.Running, time.Time{} }, 50)
		r.log.Live(b)
		r.wantWords(r.get("/"), "See this brew")
		if to := r.redirect("/brews/now"); to != "/brews/"+b.ID {
			t.Errorf("to %q", to)
		}
		page := r.get("/brews/" + b.ID)
		r.wantWords(page, "1 50 50 45")
		r.wantNoWords(page, "may not line up", "Save note", "Delete")
		if !strings.Contains(page, "data-live") {
			t.Error("the page does not grow")
		}
		r.wantNotice(r.follow("/brews/"+b.ID+"/verdict", url.Values{"rating": {"3"}}))
		r.wantNotice(r.follow("/brews/"+b.ID+"/delete", url.Values{"confirmed": {"yes"}}))
	})
}

func (r *rig) redirect(target string) string {
	r.Helper()
	return r.wait(r.begin(request("GET", target, nil)))
}
