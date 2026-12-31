package web

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

const mayPour = "It may still be pouring"

// The link drops in mid-brew, and the machine then says that it rests. That is
// not to be believed at once, whoever began the brew.
func TestALostBrewMayStillBePouring(t *testing.T) {
	for name, begin := range map[string]func(r *rig){
		"ours":           func(r *rig) { r.post("/brew", r.consent("one")) },
		"at the machine": func(r *rig) { r.m.SetState(0x22) },
	} {
		t.Run(name, func(t *testing.T) {
			site(t, func(r *rig) {
				begin(r)
				r.clock.Advance(time.Second)
				r.m.DropLink()
				r.clock.Advance(500 * time.Millisecond)
				page := r.get("/")
				r.wantWords(page, "Connecting", "The link dropped while it was brewing, so it may still be pouring. Stop it at the machine.", appButton)
				r.wantNoWords(page, "Link lost during brew", "The brew may be running") // the same news
				r.m.SetState(0x41)
				r.clock.Advance(3 * time.Second)
				if st := r.o.Status(); st.Link != link.Connected || !harmless(st.Machine.State) {
					t.Fatalf("status = %+v", st)
				}
				page = r.get("/")
				r.wantWords(page, mayPour, "The link dropped while it was brewing. Cancel, or stop it at the machine.")
				r.wantNoWords(page, "Ready to brew", "at rest again", "may be running", appButton)
				if n := strings.Count(words(page), "stop it"); n != 1 {
					t.Errorf("it is said %d times: %s", n, words(page))
				}
				for path := range everyPage {
					if path != "/recipes/bad" {
						page := r.page(path)
						r.wantCancel(page, true)
						r.wantNoBrew(page)
					}
				}
				r.clock.Advance(32 * time.Second)
				page = r.get("/")
				r.wantWords(page, "Ready to brew", appButton)
				r.wantNoWords(page, mayPour)
				r.wantCancel(page, false)
			})
		})
	}
	// Cancel ends it.
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.m.DropLink()
		r.m.SetState(0x41)
		r.clock.Advance(3 * time.Second)
		page := r.follow("/cancel", url.Values{})
		r.wantWords(page, "Cancelled · one")
		r.wantNoWords(page, mayPour)
	})
}

// A machine that was switched off is no longer pouring the next morning. It is
// looked at for half a minute all the same.
func TestTheMorningAfterALostBrew(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.m.PowerOff()
		r.clock.Advance(10 * time.Hour)
		page := r.get("/")
		r.wantWords(page, "Machine off or asleep")
		r.wantNoWords(page, "pouring", "brewing")
		r.wantCancel(page, false)
		r.m.PowerOn()
		for range 90 {
			r.clock.Advance(time.Second)
			if r.o.Status().Link == link.Connected {
				break
			}
		}
		r.clock.Advance(3 * time.Second)
		page = r.get("/")
		r.wantWords(page, "Checking that the machine is at rest", "The link dropped during the last brew. This takes half a minute.")
		r.wantNoWords(page, "pouring", "Ready to brew")
		r.wantCancel(page, true)
		r.clock.Advance(32 * time.Second)
		r.wantWords(r.get("/"), "Ready to brew")
	})
}

// What the release says is not pushed aside.
func TestReleasedAfterALostBrew(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		r.m.PowerOff()
		r.clock.Advance(time.Minute)
		page := r.follow("/release", url.Values{})
		r.wantWords(page, "The xBloom app has it", "Since", "so it may still be pouring. Stop it at the machine.")
	})
}

// The machine takes the cancel, but only its answer to the handshake says that it
// rests. So the bar can't say that it was cancelled, and Cancel stays.
func TestACancelThatOnlySeemsToHaveWorked(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Set(func(b *fakemachine.Behavior) { b.NoStateReport = true })
		r.m.DropLink()
		r.clock.Advance(3 * time.Second)
		if st := r.o.Status(); !st.StateInferred {
			t.Fatalf("status = %+v", st)
		}
		const text = "The machine took the cancel, but hasn’t said that it is at rest. Look at it to be sure."
		r.wantWords(r.follow("/cancel", url.Values{}), text)
		req := request("POST", "/cancel", url.Values{})
		req.Header.Set("Accept", "application/json")
		var answer struct{ Text string }
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, req)
		must(t, json.Unmarshal(w.Body.Bytes(), &answer))
		if answer.Text != text {
			t.Errorf("answer = %q", w.Body)
		}
	})
	// If the bar says it, nothing else does.
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		page := r.follow("/cancel", url.Values{})
		r.wantWords(page, "Cancelled · one")
		r.wantNoWords(page, "took the cancel")
	})
}

func TestTheAppMayKeepTheMachine(t *testing.T) {
	site(t, func(r *rig) {
		page := r.get("/settings")
		r.wantWords(page, "Take the machine back from the xBloom app after", "I say so")
		r.wantNoWords(page, "never")
	})
}
