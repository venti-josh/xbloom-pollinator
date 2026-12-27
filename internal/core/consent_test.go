package core

import (
	"context"
	"testing"
	"time"
)

// consent has a brew that core does not know of yet when Cancel comes: at the
// seam named at, or between BrewToken and Brew if that is "". It checks that the
// brew sends nothing, and that a new consent is good.
func consent(t *testing.T, at string, cancel func(r *rig)) {
	t.Helper()
	connected(t, func(r *rig) {
		held, goOn := make(chan struct{}), make(chan struct{})
		first := true
		hold := func(where string) {
			if where == at && first {
				first = false
				close(held)
				<-goOn
			}
		}
		r.s.seam = hold
		brew := func() error {
			token, err := r.s.BrewToken("one")
			if err != nil {
				return err
			}
			hold("")
			return r.s.Brew(context.Background(), "one", token, true, "agent:a")
		}
		must(t, r.s.SetSettings(Settings{AgentStartEnabled: true}))
		c := r.begin(brew)
		r.until(held, time.Second)
		cancel(r)
		close(goOn)
		err := c.wait()
		wantErr(t, err, ErrCancelled)
		want := "Somebody pressed Cancel after this was confirmed. Confirm it again."
		if at == "read" {
			want = "Somebody pressed Cancel just now. Ask for the brew again."
		}
		if err.Error() != want {
			t.Fatalf("message = %q", err)
		}
		r.clock.Advance(time.Minute)
		if n := count(r.codes(0), cmdRecipe); n != 0 || r.m.Starts() != 0 {
			t.Fatalf("%d recipes, %d starts after the cancel", n, r.m.Starts())
		}
		r.wantSent(0, 0, count(r.codes(0), cmdCancel))
		if _, ok := r.s.Activity(); ok {
			t.Fatal("an activity is known")
		}

		r.mute(false)
		r.begin(brew).want(nil)
		if n := count(r.codes(0), cmdCommit); n != 1 {
			t.Fatalf("%d commits", n)
		}
	})
}

func TestCancelVoidsWhatWasConfirmedBefore(t *testing.T) {
	for _, at := range []string{"read", "", "token used"} {
		t.Run("at "+at, func(t *testing.T) {
			consent(t, at, func(r *rig) { r.cancel().want(nil) })
		})
		t.Run("not confirmed at "+at, func(t *testing.T) {
			consent(t, at, func(r *rig) {
				r.mute(true)
				r.cancel().want(ErrCancelUnconfirmed)
			})
		})
	}
}

// The consent goes when Cancel is called, and one given meanwhile stays.
func TestConsentDuringACancel(t *testing.T) {
	connected(t, func(r *rig) {
		before := r.token("one")
		r.mute(true)
		c := r.cancel()
		if !c.running() {
			t.Fatal("the cancel is over")
		}
		brew := func(token string) *call {
			return r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "owner") })
		}
		brew(before).want(ErrCancelled)
		brew(before).want(ErrBadToken) // it is used up
		during := r.token("one")
		c.want(ErrCancelUnconfirmed)
		r.mute(false)
		brew(during).want(nil)
		r.wantSent(1, 0, 2)
	})
	// Also one that is refused.
	connected(t, func(r *rig) {
		token := r.token("one")
		o, err := r.s.begin(KindDial)
		must(t, err)
		o.sending = true
		r.cancel().want(ErrBusy)
		r.s.end(o)
		r.begin(func() error { return r.s.Brew(context.Background(), "one", token, true, "owner") }).want(ErrCancelled)
		r.wantSent(0, 0, 0)
	})
}
