package web

import "testing"

func TestAMachineLeftAlone(t *testing.T) {
	site(t, func(r *rig) {
		r.m.Rest()
		r.clock.Advance(0)
		r.wantWords(r.get("/"), "Ready to brew")

		r.m.Sleep()
		r.m.Weigh(0, 0) // 50 g, whatever is there
		r.clock.Advance(0)
		before := len(r.m.Frames())
		page := r.get("/")
		r.wantWords(page, "Asleep", "It wakes when you brew.")
		r.wantNoWords(page, "50 g", "Not sure")
		form := r.consent("one")
		if n := len(r.m.Frames()); n != before {
			t.Fatal("looking at the page woke the machine")
		}
		r.post("/brew", form)
		r.wantBrews(1)
	})
}
