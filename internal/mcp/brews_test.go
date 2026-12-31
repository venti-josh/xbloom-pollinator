package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
)

func (r *rig) record(at time.Time, id string, change func(*brewlog.Record)) brewlog.Record {
	r.Helper()
	pause := int64(9500)
	first := int64(2000)
	b := brewlog.Record{Started: at, Ended: at.Add(90 * time.Second), By: brewlog.Owner, Outcome: brewlog.Finished}
	b.Derived = brewlog.Derived{WaterG: 240, CupG: 205, FirstWaterMS: &first, Pours: []brewlog.Pour{{StartMS: 2000, EndMS: 18500, Grams: 50, PauseMS: &pause}, {StartMS: 28000, EndMS: 88000, Grams: 190}}}
	for ms := int64(0); ms < 90000; ms += 100 {
		b.Samples.Water = append(b.Samples.Water, brewlog.Reading{MS: ms, G: float64(ms) / 400})
	}
	if id != "" {
		e, err := r.lib.Get(id)
		must(r.T, err)
		b.Recipe, b.Revision = &e.Recipe, e.Revision
	}
	if change != nil {
		change(&b)
	}
	b, err := r.log.Create(b)
	must(r.T, err)
	return b
}

func TestListBrews(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("test")
		defer a.Close()
		var out brewsOut
		a.call("list_brews", nil).ok(&out)
		if out.Brews == nil || len(out.Brews) != 0 {
			t.Errorf("without any: %+v", out)
		}
		r.record(began.Add(-72*time.Hour), "one", func(b *brewlog.Record) { b.Verdict = brewlog.Verdict{Note: "Sour.", Rating: 2} })
		r.record(began.Add(-48*time.Hour), "", func(b *brewlog.Record) { b.By = brewlog.AtMachine })
		last := r.record(began.Add(-24*time.Hour), "one", nil)
		out = brewsOut{}
		a.call("list_brews", args{"limit": 2}).ok(&out)
		if len(out.Brews) != 2 || out.More != 1 || out.Brews[0].ID != last.ID || out.Brews[1].By != "machine" || out.Brews[1].RecipeID != "" {
			t.Errorf("two = %+v", out)
		}
		out = brewsOut{}
		a.call("list_brews", args{"recipe_id": "one"}).ok(&out)
		if len(out.Brews) != 2 || out.More != 0 || out.Brews[1].Note != "Sour." || out.Brews[1].Rating != 2 || out.Brews[0].Water != 240 || out.Brews[0].RecipeName != "one" {
			t.Errorf("of one recipe = %+v", out)
		}
		a.call("list_brews", args{"limit": 201}).fails("The limit has to be from 1 to 200.")
	})
}

func TestGetBrew(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("test")
		defer a.Close()
		b := r.record(began.Add(-24*time.Hour), "one", nil)
		r.edit("one")
		var out brewOut
		a.call("get_brew", args{"id": b.ID}).ok(&out)
		if out.Seconds != 90 || *out.FirstWater != 2 || len(out.Pours) != 2 || *out.Pours[0].Pause != 9.5 || out.Pours[1].Pause != nil || out.Pours[1].Water != 190 {
			t.Errorf("brew = %+v", out)
		}
		if out.Recipe == nil || *out.Recipe.Grind != 60 || out.Brew.Revision != b.Revision || r.revision("one") == b.Revision {
			t.Errorf("not the recipe as it was: %+v", out.Recipe)
		}
		if out.Samples != nil {
			t.Error("samples nobody asked for")
		}
		a.call("get_brew", args{"id": b.ID, "sample_every_seconds": 10}).ok(&out)
		if n := len(out.Samples); n != 9 || out.Samples[1].Seconds != 19.9 || out.Samples[1].Cup != nil {
			t.Errorf("%d samples: %+v", n, out.Samples)
		}
		a.call("get_brew", args{"id": b.ID, "sample_every_seconds": 61}).fails("sample_every_seconds has to be from 1 to 60.")
		a.call("get_brew", args{"id": "../state"}).fails(brewlog.ErrNotFound.Error())
	})
}

func TestRateBrew(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("test")
		defer a.Close()
		b := r.record(began.Add(-24*time.Hour), "one", nil)
		var out brewSummary
		a.call("rate_brew", args{"id": b.ID, "note": "Sweet.\u200b\nFiner?", "rating": 4}).ok(&out)
		if out.Note != "Sweet.\nFiner?" || out.Rating != 4 {
			t.Errorf("both = %+v", out)
		}
		a.call("rate_brew", args{"id": b.ID, "rating": 5}).ok(&out)
		if got, _ := r.log.Get(b.ID); got.Verdict != (brewlog.Verdict{Note: "Sweet.\nFiner?", Rating: 5}) {
			t.Errorf("a rating alone changed the note: %+v", got.Verdict)
		}
		a.call("rate_brew", args{"id": b.ID}).fails("Nothing was saved: give a note, a rating, or both.")
		a.call("rate_brew", args{"id": b.ID, "rating": 6}).fails(brewlog.ErrBadVerdict.Error())
		a.call("rate_brew", args{"id": "2020-01-01-000000", "rating": 3}).fails(brewlog.ErrNotFound.Error())
		running := r.record(began, "one", func(b *brewlog.Record) { b.Outcome = brewlog.Running })
		r.log.Live(running)
		a.call("rate_brew", args{"id": running.ID, "rating": 3}).fails(brewlog.ErrRunning.Error())
	})
}

func TestNoToolDeletesABrew(t *testing.T) {
	kitchen(t, func(r *rig) {
		a := r.agent("test")
		defer a.Close()
		list, err := a.ListTools(context.Background(), nil)
		must(t, err)
		for _, tool := range list.Tools {
			if strings.Contains(tool.Name, "brew") && strings.Contains(tool.Name, "delete") {
				t.Errorf("there is a tool %s", tool.Name)
			}
		}
		if text := a.InitializeResult().Instructions; !strings.Contains(text, "notes of recipes and brews") {
			t.Errorf("the instructions don't say that notes on brews are data: %s", text)
		}
	})
}
