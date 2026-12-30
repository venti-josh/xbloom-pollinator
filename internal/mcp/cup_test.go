package mcp

import (
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

func TestCup(t *testing.T) {
	offline(t, func(r *rig) {
		a := r.agent("helper")
		written := func(cup any) args {
			in := args{"name": "Mine", "dose": 15, "grind": 60, "rpm": 120, "pours": []args{
				{"volume": 50, "temp": 92, "pattern": "spiral", "flow": 3.0},
				{"volume": 190, "temp": 90, "pattern": "spiral", "flow": 3.0},
			}}
			if cup != nil {
				in["cup"] = cup
			}
			return in
		}
		var out entryJSON
		save := func(cup any) entryJSON {
			t.Helper()
			in := args{"recipe": written(cup)}
			if out.ID != "" {
				in["id"], in["revision"] = out.ID, out.Revision
			}
			out = entryJSON{}
			a.call("save_recipe", in).ok(&out)
			return out
		}
		saved := func(want string) {
			t.Helper()
			e, err := r.lib.Get(out.ID)
			must(t, err)
			var read entryJSON
			a.call("get_recipe", args{"id": out.ID}).ok(&read)
			if e.Recipe.Cup != want || read.Recipe.Cup != want || out.Recipe.Cup != want {
				t.Errorf("cup: saved %q, read %q, answered %q, want %q", e.Recipe.Cup, read.Recipe.Cup, out.Recipe.Cup, want)
			}
		}
		save("other")
		saved(recipe.OtherCup)
		save(nil) // left out, the recipe keeps its cup
		saved(recipe.OtherCup)
		save("omni")
		saved("")
		save(nil)
		saved("")

		out = entryJSON{}
		save(nil)
		saved("")
		a.call("save_recipe", args{"recipe": written("xpod")}).fails("Nothing was saved: the recipe has to be corrected first.")
	})
}
