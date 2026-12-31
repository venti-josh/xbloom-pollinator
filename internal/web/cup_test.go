package web

import (
	"strings"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

const (
	omniChosen  = `<option value="" selected>Omni dripper</option>`
	otherChosen = `<option value="other" selected>Other cup</option>`
)

func TestCupInTheEditor(t *testing.T) {
	site(t, func(r *rig) {
		for _, page := range []string{r.get("/recipes/new"), r.get("/recipes/one")} {
			if !strings.Contains(page, omniChosen) || !strings.Contains(page, `<option value="other">Other cup</option>`) {
				r.Error("the choice of cup is not there, at the Omni dripper")
			}
		}
		form := r.opened("one")
		form.Set("cup", "other")
		form.Set("dose", "bad")
		page := r.follow("/recipes/one", form)
		if !strings.Contains(page, otherChosen) {
			r.Error("the cup was lost with an error elsewhere")
		}
		form.Set("dose", "15")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Cup; got != recipe.OtherCup {
			r.Fatalf("cup = %q", got)
		}
		if !strings.Contains(r.get("/recipes/one"), otherChosen) || !strings.Contains(r.get("/recipes/new?from=one"), otherChosen) {
			r.Error("the saved cup is not chosen")
		}
		form = r.opened("one")
		form.Set("cup", "")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Cup; got != "" {
			r.Errorf("cup = %q", got)
		}
		form = r.opened("one")
		form.Set("cup", "omni")
		form.Set("dose", "bad")
		if page := r.follow("/recipes/one", form); !strings.Contains(page, omniChosen) || strings.Contains(page, `value="omni"`) {
			r.Error("omni is not shown as the Omni dripper")
		}
		form.Set("dose", "15")
		form.Set("cup", "paper")
		r.wantWords(r.follow("/recipes/one", form), "Nothing was saved", "Cup must be omni or other.")
	})
}

// Said only where it isn't the Omni dripper, to the person about to put it there.
func TestCupWhenBrewing(t *testing.T) {
	site(t, func(r *rig) {
		const says = "Use another cup, not the Omni dripper."
		r.wantNoWords(r.get("/recipes/one/brew"), says, "Omni")
		other := r.recipe("one")
		other.Cup = recipe.OtherCup
		_, err := r.lib.Save(other, "owner")
		must(r.T, err)
		r.wantWords(r.get("/recipes/one/brew"), says)
		r.wantNoWords(r.get("/"), "other cup", "Omni")
	})
}

func TestCupInVersions(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		form := r.opened("one")
		theirs := r.recipe("one")
		theirs.Cup = recipe.OtherCup
		_, err := r.lib.Save(theirs, "agent:helper")
		must(r.T, err)
		r.wantWords(r.get("/"), "Edited since.")
		r.wantWords(r.follow("/recipes/one", form), "Nothing was saved", "Cup: Other cup there, Omni dripper here")
		r.wantWords(r.get("/recipes/one/history"), "Changed by helper (agent): cup")
		for path, want := range map[string]bool{"/api/recipes/one": true, "/api/recipes/two": false, "/api/dial": false} {
			if body := r.get(path); strings.Contains(body, `"cup":"other"`) != want || !want && strings.Contains(body, `"cup"`) {
				r.Errorf("%s = %s", path, body)
			}
		}
	})
}

// Naming the Omni dripper is no change.
func TestCupOmniIsNoChange(t *testing.T) {
	before, now := testRecipe("one"), testRecipe("one")
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		form := r.opened("one")
		form.Set("cup", "omni")
		r.post("/recipes/one", form)
		r.wantNoWords(r.get("/"), "Edited since.")
		now.Cup = r.recipe("one").Cup
	})
	if _, also := numbers(now, &before); also != "" || len(differences(before, now)) != 0 {
		t.Errorf("also = %q, differences = %v", also, differences(before, now))
	}
}
