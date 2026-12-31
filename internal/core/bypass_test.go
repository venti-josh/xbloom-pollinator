package core

import (
	"os"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// How these are brewed has not been tried on a machine: no token, so no brew, and
// nothing is sent. They go on the dials, and are still known there after a restart.
func TestBypassAndASinglePourAreOnlyForADial(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		bypass, single := testRecipe("one"), testRecipe("two")
		bypass.ID, single.ID = "one", "two"
		bypass.Bypass = recipe.Bypass{VolumeML: 5, TempC: 85}
		single.Pours = single.Pours[:1]
		single.Pours[0].AgitateBefore = true
		for _, c := range []recipe.Recipe{bypass, single} {
			_, err := r.lib.Save(c, "owner")
			must(t, err)
			token, err := r.s.BrewToken(c.ID)
			wantErr(t, err, ErrNoRecipe)
			if token != "" || err.Error() != c.NoBrew() {
				t.Errorf("%s: token %q, %v", c.ID, token, err)
			}
		}
		r.wantSent(0, 0, 0)

		r.put("one", "two", "three").want(nil)
		r.wantStored(bypass, single, testRecipe("three"))
		data, err := os.ReadFile(r.s.path)
		must(t, err)
		saved, err := parseState(data)
		must(t, err)
		if got := saved.Dial.Slots[A].Recipe.Bypass; got != bypass.Bypass {
			t.Errorf("bypass in the state file = %+v", got)
		}
		if !saved.Dial.Slots[B].Recipe.Pours[0].AgitateBefore {
			t.Error("the state file lost when to shake")
		}
		for i, slot := range r.s.Dial().Slots {
			if !slot.Known || slot.Library != LibrarySame {
				t.Errorf("dial %v = %+v", Slot(i), slot)
			}
		}
	})
}
