package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

func TestConfirmShowsWhatIsBrewed(t *testing.T) {
	site(t, func(r *rig) {
		page := r.get("/recipes/one/brew")
		r.wantWords(page, "one", "15 g", "240 ml", "60", "Cup and water in place?")
		// The tap on Brew is the confirmation: nothing to tick, nothing sent without it.
		if strings.Contains(page, `type="checkbox"`) || strings.Count(page, `name="confirmed"`) != 1 ||
			!strings.Contains(page, `<button class="primary big" name="confirmed" value="yes" aria-describedby="ask">Brew</button>`) {
			r.Error("the Brew button alone does not confirm")
		}
		if tokenField.MatchString(r.get("/")) || tokenField.MatchString(r.get("/recipes/one")) {
			r.Error("a token was issued outside the confirm step")
		}
		r.getStatus("/recipes/none/brew", http.StatusNotFound)
	})
}

func TestBrewNeedsConfirmationAndToken(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		form.Del("confirmed")
		r.wantWords(r.follow("/brew", form), core.ErrNotConfirmed.Message, "Cup and water in place")

		form = r.consent("one")
		form.Del("token")
		r.wantWords(r.follow("/brew", form), core.ErrBadToken.Message)

		form = r.consent("one")
		form.Set("id", "two")
		r.wantWords(r.follow("/brew", form), core.ErrBadToken.Message)
		r.wantBrews(0)
		if codes := len(r.m.Frames()); codes > 2 {
			r.Errorf("%d frames were sent", codes) // the handshake is two
		}

		if to := r.post("/brew", r.consent("one")); to != "/" {
			r.Errorf("sent to %s", to)
		}
		r.wantBrews(1)
		if a, _ := r.svc.Activity(); a.Author != "owner" {
			r.Errorf("author = %q", a.Author)
		}
		r.wantWords(r.get("/"), "Brewing", "one", "started by you", "Cancel")
	})
}

func TestReloadDoesNotBrewTwice(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		r.post("/brew", form)
		r.wantBrews(1)
		r.setState(0x24)
		r.setState(0x41)
		r.wantWords(r.follow("/brew", form), core.ErrBadToken.Message)
		r.wantBrews(1)
	})
}

// On a phone the Brew of the list and the one below the question overlap: the
// second half of a double tap must not answer a question nobody has read.
func TestTapRightAfterTheQuestionDoesNotBrew(t *testing.T) {
	site(t, func(r *rig) {
		form := r.asked("one")
		r.clock.Advance(tooSoon - time.Millisecond)
		page := r.follow("/brew", form)
		r.wantNotice(page)
		r.wantWords(page, "Cup and water in place?")
		r.wantBrews(0)
		if codes := len(r.m.Frames()); codes > 2 {
			r.Errorf("%d frames were sent", codes) // the handshake is two
		}

		form.Set("token", tokenField.FindStringSubmatch(page)[1]) // the question starts over
		r.wantNotice(r.follow("/brew", form))
		r.wantBrews(0)

		form = r.asked("one")
		r.clock.Advance(tooSoon)
		if to := r.post("/brew", form); to != "/" {
			r.Errorf("sent to %s", to)
		}
		r.wantBrews(1)
	})
}

// A double tap sends the form twice, and the browser shows the answer to the
// second: it has to be about the brew that is starting.
func TestDoubleTapBrewsOnce(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		first, second := r.begin(request("POST", "/brew", form)), r.begin(request("POST", "/brew", form))
		if a, b := r.wait(first), r.wait(second); a != "/" || b != "/" {
			r.Errorf("sent to %s and %s", a, b)
		}
		r.wantBrews(1)
	})
}

// Two tabs, each with a token of its own.
func TestTwoTabsBrewOnce(t *testing.T) {
	site(t, func(r *rig) {
		a, b := r.consent("one"), r.consent("two")
		first := r.begin(request("POST", "/brew", a))
		r.wantWords(r.follow("/brew", b), "Starting the brew", "one · started by you")
		r.wait(first)
		r.wantBrews(1)
	})
}

func TestReplayOfAFailureSaysWhyAgain(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		for range 2 {
			page := r.follow("/brew", form)
			r.wantWords(page, "Machine off or asleep", "Try now")
			r.wantNoWords(page, core.ErrBadToken.Message)
		}
		r.m.PowerOn()
		r.post("/acquire", url.Values{})
		r.clock.Advance(3 * time.Second)
		page := r.follow("/brew", form) // the same failure, not another try
		r.wantNotice(page)
		r.wantWords(page, "Cup and water in place")
		r.wantBrews(0)
	})
}

func TestCancelWhileBrewIsOpen(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.SwallowCommit = true })
		brew := r.begin(request("POST", "/brew", r.consent("one")))
		r.clock.Advance(5 * time.Second)
		if !brew.running() {
			r.Fatal("the brew is not being started any more")
		}
		page := r.get("/")
		if !strings.Contains(page, `action="/cancel"`) {
			r.Error("no Cancel")
		}
		r.wantWords(page, "Cancel")
		cancel := r.begin(request("POST", "/cancel", url.Values{}))
		if to := r.wait(cancel); !strings.HasPrefix(to, "/") {
			r.Errorf("sent to %s", to)
		}
		if to := r.wait(brew); to != "/" {
			r.Errorf("the brew sent the browser to %s", to)
		}
		r.wantWords(r.get("/"), "one", "cancelled")
		if r.m.Starts() != 0 {
			r.Error("it brewed")
		}
	})
}

// Before the brew is an activity of the core's, the page knows of it already.
func TestCancelIsThereFromTheFirstMoment(t *testing.T) {
	offline(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport, b.ShortAck = true, true })
		r.clock.Advance(3 * time.Second)
		token, err := r.svc.BrewToken("one") // the page would not ask yet
		must(r.T, err)
		brew := r.begin(request("POST", "/brew", url.Values{"id": {"one"}, "token": {token}, "confirmed": {"yes"}}))
		if _, any := r.svc.Activity(); any || !brew.running() {
			r.Fatal("the test needs a brew that is waiting for the machine")
		}
		r.wantWords(r.get("/"), "Starting the brew", "Cancel")
		r.wantWords(r.get("/recipes/one/brew"), "Starting the brew", "Cancel")
		r.wait(brew)
		r.wantBrews(0)
	})
}

func TestCancelWhateverIsLoaded(t *testing.T) {
	site(t, func(r *rig) {
		r.wantNoWords(r.get("/"), "Cancel")
		r.setState(0x1F)
		r.wantWords(r.get("/"), "A recipe is loaded", "Cancel")
		r.wantNoWords(r.get("/"), appButton) // the core would refuse
		page := r.follow("/cancel", url.Values{})
		r.wantWords(page, "Cancelled")
		r.wantCancel(page, false)
	})
}

func TestRecipeEditedBetweenConfirmAndBrew(t *testing.T) {
	site(t, func(r *rig) {
		brew := r.consent("one")
		form := r.opened("one")
		form.Set("dose", "16")
		r.post("/recipes/one", form)
		page := r.follow("/brew", brew)
		r.wantWords(page, core.ErrRecipeChanged.Message, "16 g", "Cup and water in place?")
		r.wantBrews(0)
	})
}

func TestTokenExpires(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		r.clock.Advance(3 * time.Minute)
		r.wantWords(r.follow("/brew", form), core.ErrBadToken.Message)
		r.wantBrews(0)
	})
}

func TestBrewThatWentWrong(t *testing.T) {
	t.Run("no water", func(t *testing.T) {
		site(t, func(r *rig) {
			r.m.Set(func(b *fakemachine.Behavior) { b.NoWater = true })
			page := r.follow("/brew", r.consent("one"))
			r.wantWords(page, "Out of water", "refused", "Cancel") // it may go on when it has some
			if n := strings.Count(words(page), "before you refill"); n != 1 {
				r.Errorf("it says so %d times", n)
			}
		})
	})
	t.Run("link lost", func(t *testing.T) {
		site(t, func(r *rig) {
			r.post("/brew", r.consent("one"))
			r.m.PowerOff()
			r.clock.Advance(time.Second)
			page := r.get("/")
			const text = "The link dropped while it was brewing, so it may still be pouring. Stop it at the machine."
			r.wantWords(page, text, "link lost", "Cancel")
			r.wantNoWords(page, "Ready to brew", core.ErrMayBeBrewing.Message, "Link lost during brew") // that is the same news
			r.wantNotice(r.follow("/cancel", url.Values{}))
			r.clock.Advance(time.Hour)
			r.wantNoWords(r.get("/"), text, "Cancel")
		})
	})
	t.Run("a brew at the machine", func(t *testing.T) {
		site(t, func(r *rig) {
			brew := r.begin(request("POST", "/brew", r.consent("one")))
			r.clock.Advance(time.Second)
			r.setState(0x22)
			to := r.wait(brew)
			const text = "Somebody started a brew at the machine, so this one was not started."
			for _, page := range []string{r.get(to), r.get("/")} {
				r.wantWords(page, text, "Brewing", "Cancel")
				if n := strings.Count(words(page), text); n != 1 {
					r.Errorf("it says so %d times: %s", n, words(page))
				}
			}
			r.wantBrews(0)
		})
	})
	t.Run("no answer", func(t *testing.T) {
		site(t, func(r *rig) {
			r.m.Set(func(b *fakemachine.Behavior) { b.SwallowCommit = true })
			page := r.follow("/brew", r.consent("one"))
			r.wantWords(page, core.ErrNotAcknowledged.Message)
			if n := strings.Count(words(page), core.ErrNotAcknowledged.Message); n != 1 {
				r.Errorf("it says so %d times", n)
			}
		})
	})
}

// Script asks for the address to go to, because it cannot see a redirect's.
func TestAnswerForScript(t *testing.T) {
	site(t, func(r *rig) {
		q := request("POST", "/release", url.Values{})
		q.Header.Set("Accept", "application/json")
		a := r.begin(q)
		r.until(a.done)
		if a.Code != 200 || strings.TrimSpace(a.Body.String()) != `{"location":"/"}` {
			r.Errorf("answer = %d %s", a.Code, a.Body)
		}
	})
}

// Nothing but the brew form's POST may start one.
func TestNothingElseBrews(t *testing.T) {
	site(t, func(r *rig) {
		form := r.consent("one")
		for _, method := range []string{"GET", "HEAD", "PUT"} {
			w := httptest.NewRecorder()
			r.h.ServeHTTP(w, request(method, "/brew?"+form.Encode(), nil))
			if w.Code < 400 {
				r.Errorf("%s /brew = %d", method, w.Code)
			}
		}
		// What is in the address does not count as the form.
		r.follow("/brew?"+form.Encode(), url.Values{"id": {"one"}})
		r.putOnDial("one", "two", "three")
		r.post("/acquire", url.Values{})
		r.wantBrews(0)
		if r.o.Status().Machine.State != protocol.AutoSelector {
			r.Errorf("machine = %v", r.o.Status().Machine.State)
		}
	})
}

// The core can still end a dial write until its frames go out, so Cancel is
// there, and nothing of it is taken for a brew.
func TestCancelWhileTheDialWriteBegins(t *testing.T) {
	offline(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport, b.ShortAck = true, true })
		r.clock.Advance(0)
		r.m.DropLink() // it may have connected before that
		for i := 0; i == 0 || i < 60 && r.o.Status().Link != link.Connected; i++ {
			r.clock.Advance(time.Second)
		}
		write := r.begin(request("POST", "/dial", url.Values{"a": {"one"}, "b": {"two"}, "c": {"three"}}))
		if !write.running() {
			r.Fatal("the test needs a write that is waiting for the machine")
		}
		r.wantWords(r.get("/"), "Preparing to write", "Cancel")
		cancel := r.begin(request("POST", "/cancel", url.Values{}))
		r.wantNotice(r.get(r.wait(write)))
		r.wait(cancel)
		if d := r.svc.Dial(); d.Slots[0].Known || d.Stale {
			r.Errorf("dial = %+v", d)
		}
	})
}

// A machine out of water may go on once it has some, and the core says so.
func TestCancelWithAProblemOnTheMachine(t *testing.T) {
	site(t, func(r *rig) {
		r.setState(0x0C)
		page := r.follow("/cancel", url.Values{})
		err := r.svc.Cancel(t.Context())
		if !errors.Is(err, core.ErrCancelUnconfirmed) {
			r.Fatalf("err = %v", err)
		}
		r.wantWords(page, err.Error())
		r.wantNoWords(page, "Nothing is loaded")
	})
}

func TestEndThatWasNotConfirmed(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.setState(0x41)
		if a, _ := r.svc.Activity(); a.Outcome == core.Running { // the core waits to be sure
			page := r.get("/")
			r.wantWords(page, a.Detail, "Cancel")
			r.wantNoWords(page, "Ready to brew", "Starting")
			r.clock.Advance(time.Minute)
		}
		a, _ := r.svc.Activity()
		if a.Outcome != core.Unknown {
			r.Fatalf("activity = %+v", a)
		}
		page := r.get("/")
		r.wantWords(page, "one · not confirmed at", a.Detail, "Ready to brew")
		r.wantNoWords(page, "done", "Cancel")
	})
}

func TestCancelAfterARefusalSaysItOnce(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoWater = true })
		r.post("/brew", r.consent("one"))
		page := r.follow("/cancel", url.Values{})
		a, _ := r.svc.Activity()
		r.wantNotice(page)
		if n := strings.Count(words(page), a.Detail); n != 1 {
			r.Errorf("%q is there %d times", a.Detail, n)
		}
	})
}
