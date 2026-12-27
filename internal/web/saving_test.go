package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/library"
)

var keyField = regexp.MustCompile(`name="key" value="([^"]+)"`)

func TestDoubleTapOnSaveMakesOneRecipe(t *testing.T) {
	site(t, func(r *rig) {
		found := keyField.FindStringSubmatch(r.get("/recipes/new"))
		if found == nil {
			r.Fatal("a new recipe's form has no key")
		}
		form := recipeForm("Morning")
		form.Set("key", found[1])
		first, second := r.begin(request("POST", "/recipes", form)), r.begin(request("POST", "/recipes", form))
		if a, b := r.wait(first), r.wait(second); a != "/" || b != "/" {
			r.Errorf("sent to %s and %s", a, b)
		}
		if r.count() != 5 {
			r.Errorf("%d recipes, want 5", r.count())
		}
		// The answer was lost, he typed on and saved again: that is not dropped.
		form.Set("dose", "16")
		if to := r.post("/recipes", form); to != "/" {
			r.Errorf("sent to %s", to)
		}
		if r.count() != 5 || r.recipe("morning").DoseG != 16 {
			r.Errorf("%d recipes, %+v", r.count(), r.recipe("morning"))
		}
		// Another page has another key.
		form.Set("key", keyField.FindStringSubmatch(r.get("/recipes/new"))[1])
		r.post("/recipes", form)
		if r.count() != 6 {
			r.Errorf("%d recipes, want 6", r.count())
		}
	})
}

func TestDoubleTapOnSaveOfAnEdit(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("grind", "55")
		first, second := r.begin(request("POST", "/recipes/one", form)), r.begin(request("POST", "/recipes/one", form))
		for _, a := range []*answer{first, second} {
			if to := r.wait(a); to != "/" {
				r.Errorf("sent to %s: %s", to, words(r.get(to)))
			}
		}
		if r.recipe("one").Grind != 55 {
			r.Error("not saved")
		}
	})
}

func TestConflictShowsWhatDiffers(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("grind", "55")
		theirs := r.recipe("one")
		theirs.DoseG, theirs.Pours[1].TempC = 14, 88
		_, err := r.lib.Save(theirs, "agent:helper")
		must(r.T, err)
		r.wantWords(r.follow("/recipes/one", form), "Nothing was saved", "changed by helper", "Dose: 14 g there, 15 g here", "Grind: 60 there, 55 here", "Pour 2 temperature: 88 °C there, 90 °C here")
	})
}

// A recipe that cannot be read now must not be replaced unseen.
func TestUnreadableRecipeIsNotOverwritten(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("grind", "55")
		file := filepath.Join(r.dir, "one.yaml")
		must(r.T, os.Chmod(file, 0))
		page := r.follow("/recipes/one", form)
		r.wantWords(page, "couldn’t be saved")
		if !strings.Contains(page, `value="55"`) {
			r.Error("what was typed is gone")
		}
		must(r.T, os.Chmod(file, 0o600))
		if r.recipe("one").Grind != 60 {
			r.Error("it was overwritten")
		}
	})
}

func (r *rig) change(id string, dose float64) {
	r.Helper()
	theirs := r.recipe(id)
	theirs.DoseG = dose
	_, err := r.lib.Save(theirs, "agent:helper")
	must(r.T, err)
}

func TestDeleteAndRestoreCarryTheBase(t *testing.T) {
	site(t, func(r *rig) {
		base := url.Values{"base": {r.opened("one").Get("base")}}
		r.change("one", 14)
		page := r.follow("/recipes/one/delete", base)
		r.wantWords(page, "Nothing was deleted", "changed by helper")
		if r.recipe("one").DoseG != 14 {
			r.Error("deleted")
		}
		page = r.get("/recipes/one/history")
		r.change("one", 13)
		versions, err := r.lib.History("one")
		must(r.T, err)
		page = r.follow("/recipes/one/restore", url.Values{"hash": {versions[2].Hash}, "base": {baseField.FindStringSubmatch(page)[1]}})
		r.wantWords(page, "Nothing was restored", "changed by helper")
		if r.recipe("one").DoseG != 13 {
			r.Error("restored")
		}
		r.post("/recipes/one/restore", url.Values{"hash": {versions[2].Hash}, "base": {baseField.FindStringSubmatch(page)[1]}})
		if r.recipe("one").DoseG != 15 {
			r.Error("not restored")
		}
	})
}

// delete deletes a recipe as its editor does, and returns where that leads.
func (r *rig) delete(id string) string {
	r.Helper()
	return r.follow("/recipes/"+id+"/delete", url.Values{"base": {r.opened(id).Get("base")}})
}

var getBack = regexp.MustCompile(`action="(/recipes/[a-z]+/restore)"`)

func TestGetItBackIsOneTap(t *testing.T) {
	for name, find := range map[string]func(r *rig) string{
		"banner":       func(r *rig) string { return r.delete("one") },
		"deleted page": func(r *rig) string { r.delete("one"); return r.getStatus("/recipes/one", http.StatusNotFound) },
		"list":         func(r *rig) string { r.delete("one"); return r.get("/") },
		"dial":         func(r *rig) string { r.putOnDial("one", "two", "three"); r.delete("one"); return r.get("/") },
		"second delete": func(r *rig) string {
			form := url.Values{"base": {r.opened("one").Get("base")}}
			r.post("/recipes/one/delete", form)
			return r.follow("/recipes/one/delete", form)
		},
	} {
		t.Run(name, func(t *testing.T) {
			site(t, func(r *rig) {
				page := find(r)
				r.wantWords(page, "Get it back")
				found := getBack.FindStringSubmatch(page)
				if found == nil {
					r.Fatal("it is not a button")
				}
				for range 2 { // tapped twice
					if to := r.post(found[1], url.Values{"base": {""}}); to != "/" {
						r.Errorf("sent to %s: %s", to, words(r.get(to)))
					}
				}
				if r.recipe("one").DoseG != 15 {
					r.Errorf("recipe = %+v", r.recipe("one"))
				}
				r.wantNoWords(r.get("/"), "Get it back", "Deleted recipes")
			})
		})
	}
}

func TestDeletedRecipesRow(t *testing.T) {
	site(t, func(r *rig) {
		r.wantNoWords(r.get("/"), "Deleted recipes")
		r.putOnDial("one", "two", "three")
		r.delete("one")
		r.wantNoWords(r.get("/"), "Deleted recipes") // the dial offers it
		r.delete("four")
		page := r.get("/")
		r.wantWords(page, "Deleted recipes (1)")
		if n := strings.Count(page, `action="/recipes/four/restore"`); n != 1 {
			r.Errorf("four is offered %d times", n)
		}
		if n := strings.Count(page, `action="/recipes/one/restore"`); n != 1 {
			r.Errorf("one is offered %d times", n)
		}
	})
}

// Reading a long history takes the Pi many seconds. The page does not wait, and
// leaves the row out until it is known.
func TestDeletedRecipesDoNotHoldUpThePage(t *testing.T) {
	var b bin
	hang, calls := make(chan struct{}), 0
	slow := func() ([]library.Deletion, error) {
		if calls++; calls == 1 {
			<-hang
		}
		return []library.Deletion{{ID: "one"}}, nil
	}
	began := time.Now()
	if list := b.look(slow); list != nil || time.Since(began) > 5*time.Second {
		t.Fatalf("list = %v after %v", list, time.Since(began))
	}
	b.look(slow)
	close(hang)
	for range 100 {
		if len(b.look(slow)) == 1 {
			if list := b.look(func() ([]library.Deletion, error) { return nil, errors.New("broken") }); list != nil {
				t.Errorf("after an error = %v", list)
			}
			return
		}
	}
	t.Error("it was never known")
}

func TestHistoryShowsNumbers(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("dose", "16")
		r.post("/recipes/one", form)
		form = r.opened("one")
		form.Set("dose", "16")
		form.Set("pours[1].temp", "91")
		form.Set("rpm", "90")
		r.post("/recipes/one", form)
		changed := r.recipe("one")
		changed.Grind = 52
		must(r.T, os.WriteFile(filepath.Join(r.dir, "one.yaml"), changed.YAML(), 0o600))
		r.change("one", 14)
		page := r.get("/recipes/one/history")
		r.wantWords(page, "14 g, 240 ml, grind 52", "16 g, 240 ml, grind 52", "16 g, 240 ml, grind 60", "15 g, 240 ml, grind 60", "Changed by you: RPM and pours", "Changed outside this page")
		r.wantNoWords(page, "in the file")
		for _, bold := range []string{"<b>14 g</b>", "<b>grind 52</b>", "<b>16 g</b>"} {
			if strings.Count(page, bold) != 1 {
				r.Errorf("%s is there %d times", bold, strings.Count(page, bold))
			}
		}
		if strings.Contains(page, "<b>240 ml</b>") || strings.Contains(page, "<b>15 g</b>") {
			r.Error("a value that did not change is bold")
		}
	})
}

func TestNumbers(t *testing.T) {
	before, now := testRecipe("one"), testRecipe("two")
	now.DoseG, now.Pours[0].VolumeML, now.Pours[1].VolumeML = 15.5, 60, 200
	list, also := numbers(now, &before)
	if want := []number{{"15.5 g", true}, {"260 ml", true}, {"grind 60", false}}; !slices.Equal(list, want) || also != "name" {
		t.Errorf("numbers = %v, %q", list, also)
	}
	// The same water in other pours can only be told in words.
	now = testRecipe("one")
	now.Notes, now.Pours[0].VolumeML, now.Pours[1].VolumeML = "x", 60, 180
	if _, also := numbers(now, &before); also != "notes and pours" {
		t.Errorf("also = %q", also)
	}
	at := time.Date(2026, 5, 4, 14, 2, 0, 0, time.Local)
	if today, later := clock(at, at.Add(time.Hour)), clock(at, at.Add(24*time.Hour)); today != "14:02" || later != "4 May, 14:02" {
		t.Errorf("clock = %q and %q", today, later)
	}
}

func TestBinSurvivesAPanic(t *testing.T) {
	var b bin
	if list := b.look(func() ([]library.Deletion, error) { panic("a broken history") }); list != nil {
		t.Errorf("list = %v", list)
	}
	if list := b.look(func() ([]library.Deletion, error) { return []library.Deletion{{ID: "one"}}, nil }); len(list) != 1 {
		t.Errorf("list = %v", list)
	}
}

// Where the time ran out, the page says so and does not compare.
func TestHistoryThatIsNotReadYet(t *testing.T) {
	var s *server
	site(t, func(r *rig) {
		for _, dose := range []string{"16", "17"} {
			form := r.opened("one")
			form.Set("dose", dose)
			r.post("/recipes/one", form)
		}
		gone, cancel := context.WithCancel(context.Background())
		cancel()
		r.h.ServeHTTP(httptest.NewRecorder(), request("GET", "/recipes/one/history", nil).WithContext(gone))
		if n := len(s.past.read); n != 0 {
			r.Errorf("%d versions were read for nobody", n)
		}

		notYet := "Older versions aren’t read yet. Reload the page to go on."
		page := r.get("/recipes/one/history") // each visit reads one
		r.wantWords(page, "17 g, 240 ml, grind 60", "not compared yet", notYet)
		r.wantNoWords(page, "16 g")
		page = r.get("/recipes/one/history")
		r.wantWords(page, "17 g", "16 g", "not compared yet", notYet)
		if !strings.Contains(page, "<b>17 g</b>") {
			r.Error("what is read is not compared")
		}
		page = r.get("/recipes/one/history")
		r.wantWords(page, "15 g")
		r.wantNoWords(page, "not compared yet", notYet)
	}, func(made *server) { s, made.historyTime = made, 0 })
}

// The water a brew takes is only known of one that this page has started.
func TestWaterOfABrew(t *testing.T) {
	for name, started := range map[string]bool{"from the page": true, "by an agent": false} {
		t.Run(name, func(t *testing.T) {
			site(t, func(r *rig) {
				if started {
					r.post("/brew", r.consent("one"))
				} else {
					settings := r.svc.Settings()
					settings.AgentStartEnabled = true
					must(r.T, r.svc.SetSettings(settings))
					token, err := r.svc.BrewToken("one")
					must(r.T, err)
					done := make(chan struct{})
					go func() {
						defer close(done)
						if err := r.svc.Brew(context.Background(), "one", token, true, "agent:helper"); err != nil {
							t.Error(err)
						}
					}()
					r.until(done)
				}
				form := r.opened("one") // edited before anybody looks
				form.Set("pours[1].volume", "150")
				r.post("/recipes/one", form)
				r.m.Weigh(42, 11)
				synctest.Wait()
				if v := r.view(); !strings.HasPrefix(v.Weights, "Water ") || strings.Contains(v.Weights, " of 240 g") != started || strings.Contains(v.Weights, " of 200 g") {
					r.Errorf("weights = %q", v.Weights)
				}
			})
		})
	}
}
