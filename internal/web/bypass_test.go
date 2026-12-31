package web

import (
	"strings"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

const bypassHidden = `<fieldset class="pour bypass" id="bypass" hidden>`

func TestBypassInTheEditor(t *testing.T) {
	site(t, func(r *rig) {
		page := r.get("/recipes/one")
		if !strings.Contains(page, bypassHidden) || strings.Contains(page, `value="bypass" formnovalidate hidden`) {
			r.Error("a recipe without bypass water has its row, or nothing to add it with")
		}
		// Without script the buttons go by way of the Pi.
		form := r.opened("one")
		form.Set("do", "bypass")
		page = r.follow("/recipes/one", form)
		if strings.Contains(page, bypassHidden) || !strings.Contains(page, `value="bypass" formnovalidate hidden`) {
			r.Error("the row did not open")
		}
		form.Del("do")
		form.Set("bypass", "open")
		form.Set("bypass.volume", "200")
		form.Set("bypass.temp", "85")
		page = r.follow("/recipes/one", form)
		r.wantWords(page, "Nothing was saved", "Bypass water must be from 1 to 127 ml.")
		if !strings.Contains(page, `name="bypass.volume" aria-invalid="true"`) {
			r.Error("the field is not marked")
		}
		form.Set("bypass.volume", "5,5")
		r.wantWords(r.follow("/recipes/one", form), "Bypass water must be a whole number.")
		form.Set("bypass.volume", "5")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Bypass; got != (recipe.Bypass{VolumeML: 5, TempC: 85}) {
			r.Fatalf("bypass = %+v", got)
		}
		r.wantWords(r.get("/recipes/one"), "240 + 5 ml · ratio 1:16")

		form = r.opened("one")
		form.Set("bypass.volume", "5")
		form.Set("bypass.temp", "85")
		form.Set("do", "nobypass")
		if page := r.follow("/recipes/one", form); !strings.Contains(page, bypassHidden) || strings.Contains(page, "+ 5 ml") {
			r.Error("the row did not close")
		}
		// A row left open with nothing in it is no bypass water.
		form.Del("do")
		form.Set("bypass", "open")
		form.Set("bypass.volume", "")
		form.Set("bypass.temp", " ")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Bypass; got != (recipe.Bypass{}) {
			r.Errorf("bypass = %+v", got)
		}
	})
}

func TestWhenToShakeInTheEditor(t *testing.T) {
	site(t, func(r *rig) {
		for value, want := range map[string][2]bool{ // before, after
			"":       {},
			"before": {true, false},
			"after":  {false, true},
			"both":   {true, true},
			"yes":    {false, true}, // a page that was open before the update
		} {
			form := r.opened("one")
			form.Set("pours[0].agitate", value)
			r.post("/recipes/one", form)
			if p := r.recipe("one").Pours[0]; p.AgitateBefore != want[0] || p.Agitate != want[1] {
				r.Errorf("%q: before %v, after %v", value, p.AgitateBefore, p.Agitate)
			}
			if value == "yes" {
				value = "after"
			}
			if page := r.get("/recipes/one"); !strings.Contains(page, `<option value="`+value+`" selected>`) {
				r.Errorf("%q is not chosen", value)
			}
		}
	})
}

// What can't be brewed yet has no Brew button, and says why where he would look
// for it. It can still be chosen for a dial.
func TestOnlyForADial(t *testing.T) {
	site(t, func(r *rig) {
		bypass := r.recipe("one")
		bypass.Bypass = recipe.Bypass{VolumeML: 5, TempC: 85}
		single := r.recipe("two")
		single.Pours = single.Pours[:1]
		for _, c := range []recipe.Recipe{bypass, single} {
			_, err := r.lib.Save(c, "owner")
			must(r.T, err)
			link := `href="/recipes/` + c.ID + `/brew"`
			page := r.get("/recipes/" + c.ID)
			r.wantWords(page, c.NoBrew())
			if strings.Contains(page, link) || strings.Contains(r.get("/"), link) {
				r.Errorf("%s: there is a Brew button", c.ID)
			}
			page = r.get("/recipes/" + c.ID + "/brew")
			r.wantWords(page, c.NoBrew())
			if strings.Contains(page, `name="token"`) {
				r.Errorf("%s: the question is asked", c.ID)
			}
		}
		r.wantWords(r.get("/"), "Dial only")
		r.putOnDial("one", "two", "three")
		r.wantBrews(0)
		if !strings.Contains(r.get("/recipes/three"), `href="/recipes/three/brew"`) {
			r.Error("an ordinary recipe lost its Brew button")
		}
	})
}

func TestBypassAndShakeInVersions(t *testing.T) {
	was := testRecipe("Morning")
	now := testRecipe("Morning")
	now.Pours[0].Agitate, now.Pours[0].AgitateBefore = false, true
	now.Bypass = recipe.Bypass{VolumeML: 5, TempC: 85}
	list := strings.Join(differences(was, now), "\n")
	for _, want := range []string{"Bypass water: none there, 5 ml at 85 °C here", "Pour 1 agitate:"} {
		if !strings.Contains(list, want) {
			t.Errorf("no %q in\n%s", want, list)
		}
	}
	if shown, also := numbers(now, &was); shown[1].Text != "245 ml" || !shown[1].Changed || also != "pours and bypass water" {
		t.Errorf("numbers = %+v, also %q", shown, also)
	}
	hotter := now
	hotter.Bypass.TempC = 90
	if _, also := numbers(hotter, &now); also != "bypass water" {
		t.Errorf("also = %q", also)
	}
}
