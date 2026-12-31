package mcp

import (
	"bytes"
	"cmp"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		// The file of an Omni recipe leaves the cup out; an answer always names it.
		saved := func(want string) {
			t.Helper()
			e, err := r.lib.Get(out.ID)
			must(t, err)
			var read entryJSON
			a.call("get_recipe", args{"id": out.ID}).ok(&read)
			named := cmp.Or(want, recipe.Omni)
			if e.Recipe.Cup != want || read.Recipe.Cup != named || out.Recipe.Cup != named {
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

// What an agent reads names the cup, so that saving it over a recipe for another
// cup changes the cup too.
func TestCupOfACopy(t *testing.T) {
	data, err := os.ReadFile("../share/testdata/share.json") // for the Omni dripper
	must(t, err)
	client := &http.Client{Transport: xbloom(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Write(data)
		return w.Result(), nil
	})}
	offline(t, func(r *rig) {
		a := r.agent("helper")
		var imported importOut
		a.call("import_share_link", args{"url": shareLink}).ok(&imported)
		var read entryJSON
		a.call("get_recipe", args{"id": "one"}).ok(&read)
		for id, from := range map[string]*recipeJSON{"two": imported.Recipe, "three": read.Recipe} {
			other := testRecipe(id)
			other.ID, other.Cup = id, recipe.OtherCup
			_, err := r.lib.Save(other, "owner")
			must(t, err)
			var out entryJSON
			a.call("save_recipe", args{"id": id, "revision": r.revision(id), "recipe": from}).ok(&out)
			e, err := r.lib.Get(id)
			must(t, err)
			if from.Cup != recipe.Omni || e.Recipe.Cup != "" || out.Recipe.Cup != recipe.Omni {
				t.Errorf("%s: copied %q, saved %q, answered %q", id, from.Cup, e.Recipe.Cup, out.Recipe.Cup)
			}
		}
	}, ImportClient(client))
}

// The cup of a file that can't be read isn't known, so it has to be given.
func TestCupOfAnUnreadableFile(t *testing.T) {
	offline(t, func(r *rig) {
		a := r.agent("helper")
		file := filepath.Join(r.dir, "bad.yaml")
		broken := []byte("cup: other\nname: [\n")
		must(t, os.WriteFile(file, broken, 0o600))
		var read entryJSON
		a.call("get_recipe", args{"id": "bad"}).ok(&read)
		in := args{"name": "Mine", "dose": 15, "grind": 60, "rpm": 120, "pours": []args{
			{"volume": 50, "temp": 92, "pattern": "spiral", "flow": 3.0},
			{"volume": 190, "temp": 90, "pattern": "spiral", "flow": 3.0},
		}}
		save := args{"id": "bad", "revision": read.Revision, "recipe": in}
		a.call("save_recipe", save).fails("Nothing was saved: the saved file can't be read, so its cup isn't known.")
		if now, err := os.ReadFile(file); err != nil || !bytes.Equal(now, broken) {
			t.Errorf("the file is %q, %v", now, err)
		}
		in["cup"] = "other"
		var out entryJSON
		a.call("save_recipe", save).ok(&out)
		if out.Recipe.Cup != recipe.OtherCup {
			t.Errorf("cup = %q", out.Recipe.Cup)
		}
	})
}
