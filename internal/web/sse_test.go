package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

func TestEvents(t *testing.T) {
	offline(t, func(r *rig) {
		r.m.PowerOff()
		s := r.listen()
		defer func() { s.leave(); <-s.done }()
		time.Sleep(time.Second)
		if got := s.events(); s.header.Get("Content-Type") != "text/event-stream" || !strings.Contains(got, "data: {") || !strings.Contains(got, "Connecting…") {
			r.Fatalf("%v %q", s.header, got)
		}
		r.m.PowerOn()
		r.clock.Advance(40 * time.Second)
		time.Sleep(time.Second)
		if got := s.events(); !strings.Contains(got, `"headline":"Ready to brew"`) {
			r.Fatalf("events = %q", got)
		}
		r.post("/brew", r.consent("one"))
		time.Sleep(time.Second)
		if got := s.events(); !strings.Contains(got, `"headline":"Brewing"`) || !strings.Contains(got, `"cancel":true`) {
			r.Fatalf("events = %q", got)
		}
		// Quiet is not dead: the page has to be able to tell.
		time.Sleep(12 * time.Second)
		if got := s.events(); !strings.Contains(got, "data: {") {
			r.Fatalf("nothing in 12 s: %q", got)
		}
	})
}

// The machine's scale speaks ten times a second; a phone need not hear it all.
func TestEventsAreNotAFlood(t *testing.T) {
	site(t, func(r *rig) {
		r.post("/brew", r.consent("one"))
		s := r.listen()
		time.Sleep(time.Second)
		s.events()
		for i := range 80 {
			r.m.Weigh(float64(i), 0)
			r.clock.Advance(250 * time.Millisecond)
			time.Sleep(25 * time.Millisecond)
		}
		if n := strings.Count(s.events(), "data:"); n == 0 || n > 4 {
			r.Errorf("%d events in two seconds", n)
		}
		s.leave()
		<-s.done
	})
}

func TestEventsEndOnShutdown(t *testing.T) {
	site(t, func(r *rig) {
		var all []*stream
		for range maxStreams {
			s := r.listen()
			if !s.open() {
				r.Fatal("a stream was refused")
			}
			all = append(all, s)
		}
		if s := r.listen(); s.open() || s.code != http.StatusServiceUnavailable {
			r.Errorf("one too many = %d", s.code)
		}
		all[0].leave()
		<-all[0].done
		if s := r.listen(); !s.open() {
			r.Error("a free place was refused")
		} else {
			all[0] = s
		}
		r.stop()
		for _, s := range all {
			if s.open() {
				r.Error("a stream is still open")
			}
		}
		if s := r.listen(); s.open() || s.code != http.StatusServiceUnavailable {
			r.Errorf("after the shutdown = %d", s.code)
		}
	})
}

// A subscriber that is cut off subscribes again. One whose owner has stopped
// must not spin.
func TestEventsAfterTheOwnerStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		subscriptions := 0
		subscribe := func() (<-chan link.Status, func()) {
			subscriptions++
			c := make(chan link.Status, 1)
			if subscriptions == 1 {
				c <- link.Status{}
			}
			close(c)
			return c, func() {}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sent := 0
		follow(ctx, subscribe, func() error { sent++; return nil })
		if subscriptions < 2 || subscriptions > 10 {
			t.Errorf("%d subscriptions in 5 s", subscriptions)
		}
		if sent == 0 {
			t.Error("nothing was sent")
		}
	})
}

func TestReleaseShowsInEvents(t *testing.T) {
	site(t, func(r *rig) {
		s := r.listen()
		time.Sleep(time.Second)
		s.events()
		r.post("/release", url.Values{})
		time.Sleep(time.Second)
		if got := s.events(); !strings.Contains(got, "Released to the app since") {
			r.Errorf("events = %q", got)
		}
		s.leave()
		<-s.done
	})
}
