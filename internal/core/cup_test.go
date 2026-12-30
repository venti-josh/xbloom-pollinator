package core

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// An older program refuses a state file with a key it does not know, so a slot
// for the Omni dripper holds none for the cup.
func TestStateNamesOnlyAnotherCup(t *testing.T) {
	ownLibrary(t, func(r *rig) {
		r.play()
		file := func() string {
			data, err := os.ReadFile(r.path)
			must(t, err)
			return string(data)
		}
		put := func() {
			c := r.put("one", "two", "three")
			r.until(c.done, time.Minute)
			must(t, c.err)
		}
		put()
		if got := file(); strings.Contains(got, `"Cup"`) {
			r.Errorf("state = %s", got)
		}
		other := testRecipe("two")
		other.ID, other.Cup = "two", recipe.OtherCup
		_, err := r.lib.Save(other, "owner")
		must(t, err)
		put()
		if got := file(); strings.Count(got, `"Cup"`) != 1 || !strings.Contains(got, `"Cup": "other"`) {
			r.Errorf("state = %s", got)
		}
	})
}
