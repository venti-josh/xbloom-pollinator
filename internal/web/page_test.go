package web

import (
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
)

func TestHome(t *testing.T) {
	site(t, func(r *rig) {
		page := r.get("/")
		r.wantWords(page, "Ready to brew", "What’s on dials A, B and C isn’t known", "Choose recipes", "four", "15 g", "240 ml", "grind 60", "Let the xBloom app connect")
		r.wantNoWords(page, "Try now", "Take it back")
		r.getStatus("/nothing", http.StatusNotFound)
	})
}

func TestStatusNeverClaimsAConnection(t *testing.T) {
	offline(t, func(r *rig) {
		r.m.PowerOff()
		page := r.get("/")
		r.wantWords(page, "Connecting…")
		r.wantNoWords(page, "Ready")
		r.clock.Advance(time.Minute)
		page = r.get("/")
		r.wantWords(page, "Machine off or asleep", "Try now")
		r.wantNoWords(page, "Ready", "Cancel")
		r.m.PowerOn()
		r.post("/acquire", url.Values{})
		r.clock.Advance(3 * time.Second)
		r.wantWords(r.get("/"), "Ready to brew")
	})
}

func TestReleaseAndTakeBack(t *testing.T) {
	site(t, func(r *rig) {
		r.clock.Advance(6*time.Hour + 2*time.Minute - 3*time.Second)
		form := r.consent("one")
		page := r.follow("/release", url.Values{})
		r.wantWords(page, "The xBloom app has it", "Since 14:02, until 16:02", "Take it back")
		r.wantNoWords(page, "Ready to brew", "Let the xBloom app connect")
		r.wantWords(r.follow("/brew", form), "The xBloom app has it", "Take it back")
		r.post("/acquire", url.Values{})
		r.clock.Advance(3 * time.Second)
		r.wantWords(r.get("/"), "Ready to brew")
	})
}

func TestReleaseIsRefusedWhileBrewing(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.wantNoWords(r.get("/"), "Let the xBloom app connect")
		r.wantNotice(r.follow("/release", url.Values{}))
		if _, _, released := r.svc.Released(); released {
			r.Error("released")
		}
	})
}

func TestDial(t *testing.T) {
	site(t, func(r *rig) {
		// One recipe alone needs the other two known. The choice is kept.
		page := r.follow("/dial", url.Values{"a": {"one"}})
		r.wantWords(page, (&core.SlotsUnknownError{Slots: []core.Slot{core.B, core.C}}).Error())
		if !strings.Contains(page, `<option value="one" selected>`) {
			r.Error("the choice was lost")
		}
		r.putOnDial("one", "two", "three")
		page = r.get("/")
		r.wantWords(page, "one Dial A", "two Dial B", "three Dial C")
		r.wantNoWords(page, "known", "Write all three again")

		r.post("/dial", url.Values{"b": {"four"}})
		r.wantWords(r.get("/"), "one Dial A", "four Dial B", "three Dial C")
		r.wantWords(r.follow("/dial", url.Values{"b": {"none"}}), core.ErrNoRecipe.Message)

		form := r.opened("one")
		form.Set("dose", "16")
		r.post("/recipes/one", form)
		r.delete("three")
		r.wantWords(r.get("/"), "Edited since. Dial A has the older version", "Update", "Deleted from your recipes", "Get it back")
	})
}

// Every recipe is in the list once, whatever dials it is on, and those on a dial
// come first.
func TestOneListOfRecipes(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("two", "one", "two")
		page := r.get("/")
		r.wantWords(page, "two Dial A Dial C 15 g", "one Dial B 15 g")
		for _, id := range []string{"one", "two", "three", "four"} {
			if n := strings.Count(page, `href="/recipes/`+id+`/brew"`); n != 1 {
				r.Errorf("%s has %d Brew buttons", id, n)
			}
		}
		if at := strings.Index; at(page, `"/recipes/two"`) > at(page, `"/recipes/one"`) || at(page, `"/recipes/one"`) > at(page, `"/recipes/four"`) {
			r.Error("the list is not in the order of the dials")
		}

		// Update writes the new version to every dial that has the old one.
		r.change("two", 14)
		page = r.get("/")
		r.wantWords(page, "Edited since. Dials A and C have the older version.")
		form := url.Values{}
		for _, field := range regexp.MustCompile(`name="([abc])" value="two"`).FindAllStringSubmatch(page, -1) {
			form.Set(field[1], "two")
		}
		if len(form) != 2 {
			r.Errorf("Update sends %v", form)
		}
		r.post("/dial", form)
		r.wantNoWords(r.get("/"), "Edited since", "Update")
	})
}

func TestStaleDial(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		r.m.DropAfter(3)
		r.wantWords(r.follow("/dial", url.Values{}), "Write all three again")
		r.m.PowerOff() // it shows RETRY
		r.m.PowerOn()
		r.clock.Advance(time.Minute)
		page := r.get("/")
		r.wantWords(page, "The dials may have changed since the Pi last wrote them", "Write all three again")
		r.post("/dial", url.Values{})
		r.wantNoWords(r.get("/"), "may have changed", "Write all three again")
		r.wantBrews(0)
	})
}

func TestSettings(t *testing.T) {
	site(t, func(r *rig) {
		if to := r.post("/settings", url.Values{"agents": {"off"}}); to != "/settings" {
			r.Errorf("sent to %s", to)
		}
		if page := r.get("/settings"); !strings.Contains(page, `aria-checked="false"`) {
			r.Error("the switch is still on")
		}
		if got := r.svc.Settings(); got.AgentStartEnabled || got.ReleaseHours != 2 {
			r.Errorf("settings = %+v", got)
		}
		r.post("/settings", url.Values{"hours": {"0"}})
		if got := r.svc.Settings(); got.AgentStartEnabled || got.ReleaseHours != 0 {
			r.Errorf("settings = %+v", got)
		}
		r.wantWords(r.follow("/settings", url.Values{"hours": {"1000"}}), core.ErrBadSettings.Message)
		r.wantWords(r.follow("/settings", url.Values{"hours": {"x"}}), core.ErrBadSettings.Message)
		r.post("/settings", url.Values{"agents": {"on"}})
		if !r.svc.Settings().AgentStartEnabled {
			r.Error("agents are still off")
		}
	})
}

func TestStateFileTrouble(t *testing.T) {
	site(t, func(r *rig) {
		must(r.T, os.Chmod(filepath.Dir(r.state), 0o500))
		defer os.Chmod(filepath.Dir(r.state), 0o700)
		// The page with the recipes also has it as a problem that lasts.
		for path, form := range map[string]url.Values{"/settings": {"hours": {"4"}}, "/release": {}} {
			page := r.follow(path, form)
			r.wantWords(page, core.ErrNotSaved.Message)
			if n := strings.Count(words(page), core.ErrNotSaved.Message); n != 1 {
				r.Errorf("after %s it says so %d times", path, n)
			}
		}
	})
}

// What is on the dials is known without the library, and without a file.
func TestDialsWithoutTheLibrary(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		must(r.T, os.WriteFile(filepath.Join(r.dir, "one.yaml"), []byte("name: [\n"), 0o600))
		page := r.get("/")
		r.wantWords(page, "one Dial A This file can’t be read.", "two Dial B 15 g")
		if strings.Contains(page, "/recipes/one/brew") || strings.Count(page, `href="/recipes/one"`) != 1 {
			r.Error("a recipe that cannot be read has a Brew button, or is there twice")
		}
		must(r.T, os.Chmod(r.dir, 0))
		defer os.Chmod(r.dir, 0o700)
		page = r.get("/")
		r.wantWords(page, "The recipes can’t be read", "Dial A", "Dial B", "Dial C")
		r.wantNoBrew(page)
	})
}

// A page out of the browser's memory would show a switch or a dial as it was.
func TestPagesThatAreReadAnew(t *testing.T) {
	site(t, func(r *rig) {
		for _, path := range []string{"/", "/dials", "/settings", "/recipes/one/brew"} {
			if !regexp.MustCompile(`<main [^>]*data-fresh`).MatchString(r.get(path)) {
				r.Errorf("%s may be old", path)
			}
		}
	})
}

func TestLibraryTrouble(t *testing.T) {
	site(t, func(r *rig) {
		must(r.T, os.WriteFile(filepath.Join(r.dir, "bad.yaml"), []byte("name: [\n"), 0o600))
		odd := testRecipe("odd")
		odd.DoseG = 40
		must(r.T, os.WriteFile(filepath.Join(r.dir, "odd.yaml"), odd.YAML(), 0o600))
		page := r.get("/")
		r.wantWords(page, "bad", "This file can’t be read", "odd", "Needs fixing")
		if strings.Contains(page, "/recipes/odd/brew") || strings.Contains(page, "/recipes/bad/brew") {
			r.Error("a recipe that cannot be brewed has a Brew button")
		}
		r.wantWords(r.get("/recipes/odd"), "Dose must be a whole number")
		r.wantNotice(r.get("/recipes/odd/brew"))
		r.wantWords(r.get("/recipes/bad"), "This file can’t be read")

		must(r.T, os.Chmod(r.dir, 0))
		defer os.Chmod(r.dir, 0o700)
		page = r.get("/")
		r.wantWords(page, "The recipes can’t be read", "Ready to brew")
		if strings.Contains(page, r.dir) {
			r.Error("the page shows a path")
		}
	})
}

func TestEmptyLibrary(t *testing.T) {
	site(t, func(r *rig) {
		for _, id := range []string{"one", "two", "three", "four"} {
			must(r.T, r.lib.Delete(id, "owner"))
		}
		r.wantWords(r.get("/"), "No recipes yet", "New recipe")
	})
}

func TestSaveNew(t *testing.T) {
	site(t, func(r *rig) {
		r.wantWords(r.get("/recipes/new"), "Dose", "Pour 1", "Pour 2")
		if to := r.post("/recipes", recipeForm("Morning")); to != "/" {
			r.Errorf("sent to %s", to)
		}
		want := testRecipe("Morning")
		want.ID = "morning"
		if got := r.recipe("morning"); string(got.YAML()) != string(want.YAML()) {
			r.Errorf("saved\n%s", got.YAML())
		}
		if v, _ := r.lib.History("morning"); len(v) != 1 || v[0].Author != "owner" {
			r.Errorf("history = %+v", v)
		}
		page := r.get("/recipes/new?from=morning")
		if !strings.Contains(page, `value="Morning copy"`) || baseField.MatchString(page) {
			r.Error("a duplicate is not a new recipe")
		}
	})
}

func TestSaveKeepsWhatWasTyped(t *testing.T) {
	site(t, func(r *rig) {
		frames := len(r.m.Frames())
		form := r.opened("one")
		form.Set("dose", "a lot")
		form.Set("grind", "99")
		form.Set("pours[1].temp", "120")
		form.Set("pours[0].volume", "50.5")
		form.Set("notes", "my notes")
		page := r.follow("/recipes/one", form)
		r.wantWords(page, "Nothing was saved", "Dose must be a whole number", "Grind must be from", "Temperature must be from", "Water must be a whole number", "my notes")
		for _, typed := range []string{"a lot", "99", "120", "50.5"} {
			if !strings.Contains(page, `value="`+typed+`"`) {
				r.Errorf("%q was not kept", typed)
			}
		}
		for _, field := range []string{"dose", "grind", "pours[1].temp", "pours[0].volume"} {
			if !strings.Contains(page, `aria-describedby="error-`+field+`"`) || !strings.Contains(page, `id="error-`+field+`"`) {
				r.Errorf("%s is not marked", field)
			}
		}
		if got := r.recipe("one"); got.DoseG != 15 {
			r.Error("it was saved")
		}
		if len(r.m.Frames()) != frames {
			r.Error("something was sent to the machine")
		}
		// A comma is how half the world writes 3.2.
		form = r.opened("one")
		form.Set("pours[0].flow", "3,2")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Pours[0].FlowRate; got != 3.2 {
			r.Errorf("flow = %v", got)
		}
	})
}

func TestPoursWithoutScript(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("do", "add")
		r.wantWords(r.follow("/recipes/one", form), "Pour 3")
		form.Set("do", "remove:0")
		page := r.follow("/recipes/one", form)
		r.wantNoWords(page, "Pour 2")
		if !strings.Contains(page, `name="pours[0].volume" aria-label="Water, ml" value="190"`) {
			r.Error("the wrong pour was removed")
		}
		if len(r.recipe("one").Pours) != 2 {
			r.Error("it was saved")
		}
		// Script leaves gaps in the numbers, and a hostile form anything.
		form = r.opened("one")
		for _, key := range []string{"volume", "temp", "pattern", "agitate", "pause", "flow"} {
			form["pours[7]."+key] = form["pours[0]."+key]
			form.Del("pours[0]." + key)
		}
		form.Set("pours[99999999999999999999].volume", "1")
		form.Set("pours[-1].volume", "1")
		r.post("/recipes/one", form)
		if got := r.recipe("one").Pours; len(got) != 2 || got[0].VolumeML != 190 || got[1].VolumeML != 50 {
			r.Errorf("pours = %+v", got)
		}
	})
}

func TestSaveDoesNotOverwriteSomeoneElse(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("grind", "55")
		theirs := r.recipe("one")
		theirs.DoseG = 14
		_, err := r.lib.Save(theirs, "agent:helper")
		must(r.T, err)
		page := r.follow("/recipes/one", form)
		r.wantWords(page, "changed by helper", "while you were editing")
		if !strings.Contains(page, `value="55"`) {
			r.Error("what was typed is gone")
		}
		if got := r.recipe("one"); got.Grind != 60 || got.DoseG != 14 {
			r.Errorf("overwritten: %+v", got)
		}
		// Having seen that, saving again is meant.
		form.Set("base", baseField.FindStringSubmatch(page)[1])
		r.post("/recipes/one", form)
		if got := r.recipe("one"); got.Grind != 55 {
			r.Errorf("not saved: %+v", got)
		}
		// A form that does not say what it began from may not overwrite.
		form.Del("base")
		form.Set("grind", "50")
		r.post("/recipes/one", form)
		if got := r.recipe("one"); got.Grind != 55 {
			r.Errorf("overwritten: %+v", got)
		}
	})
}

func TestDeletedRecipeInAnOldTab(t *testing.T) {
	site(t, func(r *rig) {
		form, brew := r.opened("one"), r.consent("one")
		base := url.Values{"base": {form.Get("base")}}
		r.wantWords(r.follow("/recipes/one/delete", base), "one is deleted", "Get it back")
		r.wantWords(r.getStatus("/recipes/one", http.StatusNotFound), "was deleted", "Get it back")
		r.wantWords(r.follow("/recipes/one/delete", base), "That recipe is deleted", "Get it back")
		if to := r.post("/brew", brew); !strings.HasPrefix(to, "/?") {
			r.Errorf("sent to %s", to)
		}
		page := r.follow("/recipes/one", form)
		r.wantWords(page, "deleted while you were editing", "Pour 2")
		if !strings.Contains(page, `action="/recipes"`) || r.count() != 3 {
			r.Error("saving would not make a new recipe")
		}
		page = r.get("/recipes/one/history")
		r.wantWords(page, "Restore")
		hash := page[strings.Index(page, `name="hash" value="`)+len(`name="hash" value="`):][:40]
		if to := r.post("/recipes/one/restore", url.Values{"hash": {hash}}); to != "/recipes/one" {
			r.Errorf("sent to %s", to)
		}
		r.wantBrews(0)
	})
}

func TestHistory(t *testing.T) {
	site(t, func(r *rig) {
		r.wantWords(r.get("/recipes/one/history"), "No history yet")
		mine := r.opened("one")
		mine.Set("dose", "16")
		r.post("/recipes/one", mine)
		theirs := r.recipe("one")
		theirs.DoseG = 14
		_, err := r.lib.Save(theirs, "agent:helper")
		must(r.T, err)
		page := r.get("/recipes/one/history")
		r.wantWords(page, "helper", "you", "Restore")
		if strings.Contains(words(page), "Update one") {
			r.Error("the page shows a commit message")
		}
		versions, _ := r.lib.History("one")
		r.post("/recipes/one/restore", url.Values{"hash": {versions[1].Hash}, "base": {baseField.FindStringSubmatch(page)[1]}})
		if got := r.recipe("one"); got.DoseG != 16 {
			r.Errorf("dose = %v", got.DoseG)
		}
		r.wantWords(r.follow("/recipes/one/restore", url.Values{"hash": {strings.Repeat("0", 40)}}), "That version isn’t in the history")
		r.getStatus("/recipes/never/history", http.StatusNotFound)
	})
}

func TestLibraryThatCannotBeWritten(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("grind", "55")
		must(r.T, os.Chmod(r.dir, 0o500))
		defer os.Chmod(r.dir, 0o700)
		page := r.follow("/recipes/one", form)
		r.wantWords(page, "couldn’t be saved to the memory card")
		if !strings.Contains(page, `value="55"`) || strings.Contains(page, r.dir) {
			r.Error("what was typed is gone, or the page shows a path")
		}
		r.wantWords(r.follow("/recipes/one/delete", url.Values{"base": {form.Get("base")}}), "couldn’t be saved to the memory card")
	})
}

// Whatever is in a recipe is text, and an ID from the address goes to the
// library only.
func TestHostileText(t *testing.T) {
	site(t, func(r *rig) {
		nasty := `</textarea><script>alert(1)</script>"'><img src=x onerror=alert(2)>`
		bad := testRecipe(nasty)
		bad.Notes = nasty
		saved, err := r.lib.Save(bad, "agent:"+nasty)
		must(r.T, err)
		r.putOnDial(saved.ID, "two", "three")
		_, err = r.svc.BrewToken(saved.ID)
		must(r.T, err)
		r.post("/brew", r.consent(saved.ID))
		for _, page := range []string{
			r.get("/"), r.get("/recipes/" + saved.ID), r.get("/recipes/" + saved.ID + "/brew"),
			r.get("/recipes/" + saved.ID + "/history"), r.get("/recipes/new?from=" + saved.ID), r.get("/api/status"),
		} {
			if strings.Contains(page, "<script>alert") || strings.Contains(page, "<img") {
				r.Errorf("not escaped: %s", page)
			}
		}
		for _, id := range []string{"..", "%2e%2e%2fstate", "one.yaml", "%2Fetc%2Fpasswd", "ONE", "one%00"} {
			for _, rest := range []string{"", "/brew", "/history"} {
				w := httptest.NewRecorder()
				r.h.ServeHTTP(w, request("GET", "/recipes/"+id+rest, nil))
				if w.Code != http.StatusNotFound && w.Code != http.StatusTemporaryRedirect && w.Code != http.StatusMovedPermanently {
					r.Errorf("GET %s%s = %d", id, rest, w.Code)
				}
			}
		}
		to := r.post("/brew", url.Values{"id": {"//evil.example/"}, "token": {"x"}, "confirmed": {"yes"}})
		if u, err := url.Parse(to); err != nil || u.Host != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") {
			r.Errorf("sent to %s", to)
		}
	})
}

// xbloom answers the import instead of the internet.
type xbloom func(*http.Request) (*http.Response, error)

func (f xbloom) RoundTrip(q *http.Request) (*http.Response, error) { return f(q) }

func shared(t *testing.T, change func(vo map[string]any)) Option {
	t.Helper()
	data, err := os.ReadFile("../share/testdata/share.json")
	must(t, err)
	var reply map[string]any
	must(t, json.Unmarshal(data, &reply))
	change(reply["recipeVo"].(map[string]any))
	return ImportClient(&http.Client{Transport: xbloom(func(q *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		json.NewEncoder(w).Encode(reply)
		return w.Result(), nil
	})})
}

const shareLink = "https://share-h5.xbloom.com/?id=MADEUP"

func TestImport(t *testing.T) {
	site(t, func(r *rig) {
		page := r.follow("/import", url.Values{"link": {shareLink}})
		about := "say whether to agitate before pour 1"
		lasting := "xBloom's version adds 150 ml of bypass water at 72 °C, not included here.\nxBloom's version uses boiling water for pour 1, which can't be set here."
		r.wantWords(page, "Not saved yet. Check these first", "The notes say what differs from xBloom’s version.", "Dose must be a whole number", "Temperature must be from")
		if !strings.Contains(page, `value="25"`) || !strings.Contains(page, `action="/recipes"`) {
			r.Error("the editor is not filled in")
		}
		if at := strings.Index(page, about); at < strings.Index(page, `<legend class="unseen">Pour 1`) || at > strings.Index(page, `<legend class="unseen">Pour 2`) || strings.Count(page, about) != 1 {
			r.Error("what is about the first pour is not inside it, once")
		}
		notes := func(page string) string {
			_, rest, _ := strings.Cut(page, `<textarea id="notes"`)
			text, _, _ := strings.Cut(rest[strings.Index(rest, ">")+1:], "</textarea>")
			return strings.TrimSpace(html.UnescapeString(text))
		}
		// Only what makes the coffee differ for good is worth keeping.
		if got := notes(page); got != lasting {
			r.Errorf("notes = %q", got)
		}
		if strings.Count(page, "bypass water at") != 1 || strings.Count(page, "boiling") != 1 {
			r.Error("what is in the notes is said elsewhere too")
		}
		if r.count() != 4 {
			r.Error("it was saved")
		}

		// What there is to check stays while he corrects, with its own pour.
		form := recipeForm("Theirs")
		form.Set("dose", "25")
		form.Set("imported", importedField.FindStringSubmatch(page)[1])
		form.Set("pours[1].from", "1")
		page = r.follow("/recipes", form)
		r.wantWords(page, "Nothing was saved")
		r.wantNoWords(page, "are gone")
		if strings.Index(page, about) < strings.Index(page, `<legend class="unseen">Pour 2`) {
			r.Error("the warning did not go with its pour")
		}

		// After a restart they are gone, which he has to know.
		form.Set("imported", "from before the restart")
		page = r.follow("/recipes", form)
		r.wantWords(page, "Nothing was saved", "The warnings from the import are gone. Import the recipe again to see them.", "Bring one in from xBloom")
	}, shared(t, func(vo map[string]any) {
		vo["dose"], vo["isEnableBypassWater"], vo["bypassVolume"] = 25.0, 1.0, 150.0
		vo["pourList"].([]any)[0].(map[string]any)["temperature"] = 98.0
		delete(vo["pourList"].([]any)[0].(map[string]any), "isEnableVibrationBefore")
	}))
}

var importedField = regexp.MustCompile(`name="imported" value="([^"]+)"`)

func TestImportFailures(t *testing.T) {
	site(t, func(r *rig) {
		page := r.follow("/import", url.Values{"link": {"not a link"}})
		r.wantWords(page, "That is not an xBloom share link.")
		if !strings.Contains(page, `value="not a link"`) {
			r.Error("the link was not kept")
		}
		r.wantWords(r.follow("/import", url.Values{"link": {shareLink}}), "xBloom couldn't be reached.")
	}, ImportClient(&http.Client{Transport: xbloom(func(*http.Request) (*http.Response, error) { return nil, errors.New("no internet") })}))
}

// What was typed is kept in memory, and not for ever.
func TestForgottenDraft(t *testing.T) {
	site(t, func(r *rig) {
		r.wantWords(r.get("/recipes/one?draft=GONE"), "What you typed is no longer here")
		r.wantNoWords(r.get("/?n=GONE"), "no longer")
		form := r.opened("one")
		form.Set("dose", "bad")
		first := r.post("/recipes/one", form)
		for range 2 * shelfSize {
			r.post("/recipes/one", form)
		}
		r.wantWords(r.get(first), "What you typed is no longer here")
	})
}

func TestAPI(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		for path, want := range map[string]string{
			"/api/status":              `"link":"connected","machine":"auto selector"`,
			"/api/dial":                `"id":"one"`,
			"/api/recipes":             `"id":"four"`,
			"/api/recipes/one":         `"dose":15`,
			"/api/recipes/one/history": `[]`,
			"/api/settings":            `"agentStartEnabled":true`,
		} {
			body := r.get(path)
			if !json.Valid([]byte(body)) || !strings.Contains(body, want) {
				r.Errorf("%s = %s", path, body)
			}
		}
		if body := r.getStatus("/api/recipes/none", http.StatusNotFound); !json.Valid([]byte(body)) {
			r.Errorf("404 = %s", body)
		}
		if body := r.getStatus("/api/nothing", http.StatusNotFound); !json.Valid([]byte(body)) {
			r.Errorf("404 = %s", body)
		}
	})
}

// Everything a page asks for is on the Pi.
func TestNothingFromElsewhere(t *testing.T) {
	site(t, func(r *rig) {
		for _, name := range regexp.MustCompile(`url\(([^)]+)\)`).FindAllStringSubmatch(r.get("/static/app.css"), -1) {
			r.get("/static/" + name[1]) // the pictures only the style asks for
		}
		page := r.get("/")
		for _, attribute := range []string{`src="`, `href="`} {
			for _, part := range strings.Split(page, attribute)[1:] {
				to, _, _ := strings.Cut(part, `"`)
				if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") {
					r.Errorf("%s%s", attribute, to)
				}
				if strings.HasPrefix(to, "/static/") {
					w := httptest.NewRecorder()
					r.h.ServeHTTP(w, request("GET", to, nil))
					if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
						r.Errorf("GET %s = %d %v", to, w.Code, w.Header())
					}
				}
			}
		}
		if strings.Contains(page, " style=") || strings.Contains(page, " onclick") {
			r.Error("the policy forbids inline style and script")
		}
	})
}

func TestInferredStateIsNotCertain(t *testing.T) {
	offline(t, func(r *rig) {
		r.m.SetState(0x1F)
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		r.clock.Advance(3 * time.Second)
		if !r.o.Status().StateInferred {
			r.Skip("the fake reported its state")
		}
		r.wantWords(r.get("/"), "Probably", "Cancel")
	})
}

// What is under the editor works on the recipe as it is saved, so it is not
// offered beside something else.
func TestUnsavedEditorOffersNoBrew(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("dose", "bad")
		if !strings.Contains(r.get("/recipes/one"), "/recipes/one/brew") || strings.Contains(r.follow("/recipes/one", form), "/recipes/one/brew") {
			r.Error("Brew is there beside a draft, or never")
		}
	})
}

// A deleted recipe that is on a dial has its button there, and only there.
func TestDeletedRecipeOnADial(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		back := regexp.MustCompile(`action="/recipes/\w+/restore"`)
		for id, want := range map[string]int{"one": 1, "four": 2} { // four: in the notice, and in the list
			page := r.follow("/recipes/"+id+"/delete", url.Values{"base": {r.opened(id).Get("base")}})
			r.wantWords(page, id+" is deleted.")
			if got := strings.Count(page, `action="/recipes/`+id+`/restore"`); got != want || !back.MatchString(page) {
				r.Errorf("%s can be brought back in %d places, want %d", id, got, want)
			}
		}
	})
}

func TestReleaseTimeWords(t *testing.T) {
	site(t, func(r *rig) {
		r.wantWords(r.get("/settings"), "Take the machine back from the xBloom app after", "2 hours", "I say so")
		r.wantNoWords(r.get("/settings"), "No limit", "Give the xBloom app")
	})
}
