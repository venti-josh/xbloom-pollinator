package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
)

const appButton = "Let the xBloom app connect"

func (r *rig) mute(on bool) { r.m.Set(func(b *fakemachine.Behavior) { b.Mute = on }) }

// wantCancel checks whether a person can see a Cancel on a page.
func (r *rig) wantCancel(page string, want bool) {
	r.Helper()
	if got := strings.Contains(seen(page), `action="/cancel"`); got != want {
		r.Errorf("Cancel is there: %v, want %v: %s", got, want, words(page))
	}
}

// everyPage is one of each kind.
var everyPage = map[string]int{
	"/": 200, "/recipes/one/brew": 200, "/recipes/one": 200, "/recipes/new": 200, "/recipes/one/history": 200,
	"/recipes/bad": 200, "/recipes/none": 404, "/nothing": 404,
}

func (r *rig) addUnreadable() {
	must(r.T, os.WriteFile(filepath.Join(r.dir, "bad.yaml"), []byte("name: [\n"), 0o600))
}

// The machine goes silent, and what it said last is that it rests. The core says
// that the recipe may still be loaded, and so must the page.
func TestSilentMachineMayBeLoaded(t *testing.T) {
	for name, trigger := range map[string]func(r *rig){
		"the brew failed": func(r *rig) { r.post("/brew", r.consent("one")) },
		"the cancel was not confirmed": func(r *rig) {
			form := r.consent("one")
			brew := r.begin(request("POST", "/brew", form))
			r.clock.Advance(4 * time.Second)
			r.wait(r.begin(request("POST", "/cancel", url.Values{})))
			r.wait(brew)
		},
	} {
		t.Run(name, func(t *testing.T) {
			site(t, func(r *rig) {
				r.consent("one")
				r.mute(true)
				trigger(r)
				if !r.svc.MayBeLoaded() || !harmless(r.o.Status().Machine.State) {
					r.Fatal("the test needs a machine that may be loaded and last said that it rests")
				}
				r.clock.Advance(time.Hour) // time clears nothing
				for path := range everyPage {
					if path == "/recipes/bad" {
						r.addUnreadable()
					}
					page := r.page(path)
					r.wantCancel(page, true)
					r.wantWords(page, "A recipe may be loaded")
					r.wantNoWords(page, "Ready to brew", appButton)
				}
				page := r.get("/")
				r.wantWords(page, map[string]string{
					"the brew failed":              "It could still start. Cancel it, or stop it at the machine.",
					"the cancel was not confirmed": "The machine didn’t confirm the cancel, so it could still brew. Cancel again, or stop it at the machine.",
				}[name])
				r.wantNoWords(page, "did not confirm", "Cancelled")
				if n := strings.Count(words(page), "stop it"); n != 1 {
					r.Errorf("it is said %d times: %s", n, words(page))
				}
				r.wantNoBrew(page)
				r.wantNoBrew(r.get("/recipes/one"))
				r.mute(false)
				page = r.follow("/cancel", url.Values{})
				r.wantWords(page, "Cancelled · one")
				r.wantCancel(page, false)
				r.clock.Advance(afterCancel)
				r.wantWords(r.get("/"), "Ready to brew", appButton)
			})
		})
	}
}

func (r *rig) page(path string) string { r.Helper(); return r.getStatus(path, everyPage[path]) }

func (r *rig) wantNoBrew(page string) {
	r.Helper()
	if strings.Contains(seen(page), `/brew"`) {
		r.Error("Brew is offered")
	}
}

func TestCancelOnEveryPage(t *testing.T) {
	site(t, func(r *rig) {
		r.addUnreadable()
		for path := range everyPage {
			if path != "/recipes/one/brew" {
				r.wantCancel(r.page(path), false)
			}
		}
		if !strings.Contains(seen(r.get("/")), `/recipes/one/brew"`) || !strings.Contains(seen(r.get("/recipes/one")), `/recipes/one/brew"`) {
			r.Error("Brew is not offered at rest")
		}
		r.post("/brew", r.consent("one"))
		for path := range everyPage {
			page := r.page(path)
			r.wantCancel(page, true)
			r.wantWords(page, "Brewing", "one")
			r.wantNoBrew(page)
		}
	})
}

var cancelForm = regexp.MustCompile(`(?s)<form method="post" action="/cancel"`)

// Without script the browser stays on the confirm page until the brew has
// started, so its Cancel must have been there before.
func TestCancelFromTheConfirmPageOneIsOn(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.SwallowCommit = true })
		page := r.get("/recipes/one/brew")
		if !cancelForm.MatchString(seen(page)) {
			r.Fatal("the confirm page has no Cancel before the brew")
		}
		form := url.Values{"id": {"one"}, "token": {tokenField.FindStringSubmatch(page)[1]}, "confirmed": {"yes"}}
		r.clock.Advance(tooSoon)
		brew := r.begin(request("POST", "/brew", form))
		r.clock.Advance(5 * time.Second)
		if !brew.running() {
			r.Fatal("the brew is not being started any more")
		}
		r.wait(r.begin(request("POST", "/cancel", url.Values{})))
		r.wait(brew)
		r.wantWords(r.get("/"), "one", "cancelled", "Ready to brew")
		if r.m.Starts() != 0 {
			r.Error("it brewed")
		}
	})
}

// Without script Cancel leaves the editor, and what was typed comes back.
func TestCancelFromTheEditorKeepsWhatWasTyped(t *testing.T) {
	site(t, func(r *rig) {
		form := r.opened("one")
		form.Set("id", "one")
		form.Set("notes", "half a thought")
		r.post("/brew", r.consent("one"))
		if !strings.Contains(r.get("/recipes/one"), `form="recipe" formaction="/cancel"`) {
			r.Error("Cancel does not send what was typed along")
		}
		page := r.follow("/cancel", form)
		r.wantWords(page, "Cancelled. What you typed is still here, and not saved.", "half a thought", "Pour 2")
		r.wantCancel(page, false)
		if r.recipe("one").Notes != "" {
			r.Error("it was saved")
		}

		// Script stays where it is, and the bar says it.
		r.setState(0x1F)
		q := request("POST", "/cancel", url.Values{})
		q.Header.Set("Accept", "application/json")
		a := r.begin(q)
		r.until(a.done)
		if a.Body.String() != `{"location":"/"}`+"\n" {
			r.Errorf("answer = %s", a.Body)
		}
	})
}

// The question and Brew are only there when the machine can.
func TestConfirmWhenTheMachineCannot(t *testing.T) {
	asks := func(r *rig, page string) bool {
		r.Helper()
		question, token := strings.Contains(page, "Cup and water in place"), tokenField.MatchString(page)
		if question != token {
			r.Error("the question and the token do not go together")
		}
		return question
	}
	offline(t, func(r *rig) {
		r.m.PowerOff()
		page := r.get("/recipes/one/brew")
		r.wantWords(page, "Connecting…", "one")
		if asks(r, page) {
			r.Error("it asks while connecting")
		}
		r.clock.Advance(time.Minute)
		page = r.get("/recipes/one/brew")
		r.wantWords(page, "Machine off or asleep", "Try now")
		if asks(r, page) {
			r.Error("it asks while the machine is off")
		}
		r.m.PowerOn()
		if to := r.post("/acquire", url.Values{"id": {"one"}}); to != "/recipes/one/brew" {
			r.Errorf("Try now leads to %s", to)
		}
		r.clock.Advance(3 * time.Second)
		if !asks(r, r.get("/recipes/one/brew")) {
			r.Error("it does not ask when the machine is ready")
		}
		r.post("/release", url.Values{})
		page = r.get("/recipes/one/brew")
		r.wantWords(page, "Take it back")
		if asks(r, page) {
			r.Error("it asks while the app has the machine")
		}
		r.post("/acquire", url.Values{})
		r.clock.Advance(3 * time.Second)

		// Once it has started there is the status and Cancel, and nothing else.
		r.post("/brew", r.consent("one"))
		page = r.get("/recipes/one/brew")
		r.wantWords(page, "Brewing", "one")
		if asks(r, page) || strings.Contains(page, `class="facts"`) {
			r.Error("the question is still there during the brew")
		}
	})
}

// What the card says is not said again in a box.
func TestRefusalIsSaidOnce(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		page := r.follow("/brew", form)
		r.wantWords(page, "Machine off or asleep")
		if noticeText.MatchString(page) {
			r.Error("a second box says so too")
		}
		r.wantBrews(0)
	})
}

func TestStatusIsOnRefusedRequestsToo(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		a := r.begin(request("POST", "/recipes", url.Values{"notes": {strings.Repeat("x", 2*maxBody)}}))
		r.until(a.done)
		if a.Code != http.StatusRequestEntityTooLarge {
			r.Errorf("answer = %d", a.Code)
		}
		r.wantCancel(a.Body.String(), true)
	})
}

// offered is what can be tapped to begin something, in place of Cancel.
var offered = regexp.MustCompile(`/brew"|action="/(dial|release)"`)

// For some seconds the bar stays where Cancel was, and nothing takes its place.
func TestCancelledIsSaid(t *testing.T) {
	site(t, func(r *rig) {
		r.addUnreadable()
		r.putOnDial("one", "two", "three")
		r.change("two", 14) // so that its dial has Update
		r.post("/brew", r.consent("one"))
		r.clock.Advance(3 * time.Second)
		r.wantNoWords(r.get("/"), "Cancelled")
		cancel := r.begin(request("POST", "/cancel", url.Values{}))
		if to := r.wait(cancel); to != "/" {
			r.Errorf("sent to %s", to)
		}
		if st := r.o.Status(); !harmless(st.Machine.State) {
			r.Fatalf("machine = %+v", st.Machine)
		}
		r.clock.Advance(afterCancel - time.Second)
		for path := range everyPage {
			page := r.page(path)
			r.wantWords(page, "Cancelled · one")
			r.wantCancel(page, false)
			if at := offered.FindString(seen(page)); at != "" {
				r.Errorf("%s offers %s", path, at)
			}
		}
		r.clock.Advance(time.Second)
		for path := range everyPage {
			r.wantNoWords(r.page(path), "Cancelled")
		}
		if n := len(offered.FindAllString(seen(r.get("/")), -1)); n < 5 {
			r.Errorf("only %d things are offered again", n)
		}
	})
}

// A brew that begins in these seconds has its Cancel at once, also if it ends in
// them.
func TestCancelledNeverCoversABrew(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.post("/cancel", url.Values{})
		token, err := r.svc.BrewToken("two") // as an agent asks for one
		must(r.T, err)
		brewed := make(chan struct{})
		go func() {
			defer close(brewed)
			if err := r.svc.Brew(context.Background(), "two", token, true, "owner"); err != nil {
				t.Error(err)
			}
		}()
		r.until(brewed)
		if v := r.view(); !v.Cancel || v.Cancelled != "" || v.Name != "two" {
			r.Errorf("status = %+v", v)
		}
		r.setState(0x24)
		if v := r.view(); v.Cancelled != "" {
			r.Errorf("after the next brew: %+v", v)
		}
	})
	site(t, func(r *rig) {
		r.setState(0x1F) // started at the machine
		r.post("/cancel", url.Values{})
		if v := r.view(); v.Cancelled != "Cancelled" {
			r.Errorf("status = %+v", v)
		}
		r.setState(0x1F)
		if v := r.view(); !v.Cancel || v.Cancelled != "" {
			r.Errorf("status = %+v", v)
		}
	})
}

// view is the status as the page has it now.
func (r *rig) view() Status {
	r.Helper()
	var v Status
	must(r.T, json.Unmarshal([]byte(r.get("/api/status")), &v))
	return v
}

// The dials cannot be written while something is loaded or brewing.
func TestDialsAreOfferedWithBrew(t *testing.T) {
	site(t, func(r *rig) {
		r.putOnDial("one", "two", "three")
		r.change("two", 14)
		if n := strings.Count(seen(r.get("/")), `action="/dial"`); n != 2 {
			r.Errorf("at rest there are %d forms for the dials, want Update and Change the dials", n)
		}
		if !strings.Contains(seen(r.get("/recipes/one")), `action="/dial"`) {
			r.Error("the editor does not offer the dials at rest")
		}
		r.post("/brew", r.consent("one"))
		for _, path := range []string{"/", "/recipes/one"} {
			page := r.get(path)
			r.wantNoWords(page, "Put on dial", "Change the dials", "Update")
			if strings.Contains(seen(page), `action="/dial"`) {
				r.Errorf("%s offers the dials during a brew", path)
			}
		}
	})
}
