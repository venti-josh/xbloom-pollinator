package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

func (r *rig) wantReleased(want bool) (since, until time.Time) {
	r.Helper()
	synctest.Wait()
	since, until, released := r.s.Released()
	state := r.o.Status().Link
	if released != want || (state == link.Released) != want {
		r.Fatalf("released = %v, link %v, want %v", released, state, want)
	}
	return since, until
}

func TestReleaseEndsByItself(t *testing.T) {
	connected(t, func(r *rig) {
		must(t, r.s.Release())
		since, until := r.wantReleased(true)
		if !since.Equal(r.clock.Now()) || until.Sub(since) != 2*time.Hour {
			t.Fatalf("released from %v to %v", since, until)
		}
		c := r.brew("one")
		c.want(ErrMachineOff)
		r.clock.Advance(2*time.Hour - time.Second)
		r.wantReleased(true)
		r.clock.Advance(4 * time.Second)
		r.wantReleased(false)
		if r.o.Status().Link != link.Connected {
			t.Fatal("not connected again")
		}

		must(t, r.s.Release())
		must(t, r.s.Release()) // again changes nothing
		must(t, r.s.Acquire())
		must(t, r.s.Acquire())
		r.clock.Advance(3 * time.Second)
		r.wantReleased(false)

		must(t, r.s.SetSettings(Settings{ReleaseHours: 0}))
		must(t, r.s.Release())
		r.clock.Advance(100 * time.Hour)
		if _, until := r.wantReleased(true); !until.IsZero() {
			t.Fatalf("ends at %v", until)
		}
		r.boot()
		r.wantReleased(true)
		must(t, r.s.Acquire())
		r.boot()
		r.connect()
		r.wantReleased(false)
	})
}

func TestReleaseSurvivesARestart(t *testing.T) {
	released := func(t *testing.T, test func(r *rig, since time.Time)) {
		t.Helper()
		connected(t, func(r *rig) {
			must(t, r.s.Release())
			since, _ := r.wantReleased(true)
			r.clock.Advance(30 * time.Minute)
			test(r, since)
		})
	}
	same := func(r *rig, since time.Time) {
		r.Helper()
		s, u := r.wantReleased(true)
		if !s.Equal(since) || !u.Equal(since.Add(2*time.Hour)) {
			r.Fatalf("released from %v to %v, want from %v", s, u, since)
		}
	}
	released(t, func(r *rig, since time.Time) {
		r.boot()
		same(r, since)
		r.clock.Advance(89 * time.Minute)
		same(r, since)
		r.clock.Advance(2 * time.Minute)
		r.wantReleased(false)
		r.boot()
		r.connect()
		r.wantReleased(false)
	})
	released(t, func(r *rig, since time.Time) { // over before the restart
		r.wall.step(3 * time.Hour)
		r.boot()
		r.connect()
		r.wantReleased(false)
	})
	released(t, func(r *rig, since time.Time) { // the Pi wakes up in 1970, then learns the time
		wrong := time.Unix(0, 0).Sub(r.wall.Now())
		r.wall.step(wrong)
		r.boot()
		same(r, since)
		r.clock.Advance(10 * time.Minute)
		r.wall.step(-wrong)
		r.clock.Advance(2 * time.Minute)
		same(r, since)
		r.clock.Advance(80 * time.Minute)
		r.wantReleased(false)
	})
	released(t, func(r *rig, since time.Time) { // and never learns the time
		r.wall.step(time.Unix(0, 0).Sub(r.wall.Now()))
		r.boot()
		r.clock.Advance(119 * time.Minute)
		same(r, since)
		r.clock.Advance(2 * time.Minute)
		r.wantReleased(false)
	})
}

// The clock is set during a release that began on the wrong time.
func TestReleaseWithAChangingClock(t *testing.T) {
	for _, step := range []time.Duration{40 * 24 * time.Hour, -40 * 24 * time.Hour} {
		connected(t, func(r *rig) {
			must(t, r.s.Release())
			since, _ := r.wantReleased(true)
			r.clock.Advance(10 * time.Minute)
			r.wall.step(step)
			r.clock.Advance(2 * time.Minute)
			for range 2 {
				s, u := r.wantReleased(true)
				if !s.Equal(since.Add(step)) || u.Sub(s) != 2*time.Hour {
					t.Fatalf("released from %v to %v, want from %v", s, u, since.Add(step))
				}
				r.boot() // the corrected times were saved
			}
			r.clock.Advance(107 * time.Minute)
			r.wantReleased(true)
			r.clock.Advance(2 * time.Minute)
			r.wantReleased(false)
		})
	}
}

func TestReleaseRefusedWhileBrewing(t *testing.T) {
	connected(t, func(r *rig) {
		r.set(commitWaits)
		c := r.brew("one")
		for c.running() {
			wantErr(t, r.s.Release(), ErrBusy)
			r.clock.Advance(500 * time.Millisecond)
		}
		c.want(nil)
		wantErr(t, r.s.Release(), ErrBusy)
		r.setState(0x10)
		wantErr(t, r.s.Release(), ErrBusy)
		r.setState(0x24)
		synctest.Wait()
		must(t, r.s.Release())
	})
	connected(t, func(r *rig) { // begun at the machine
		r.setState(0x10)
		synctest.Wait()
		wantErr(t, r.s.Release(), ErrBusy)
	})
}

func TestSettings(t *testing.T) {
	service(t, func(r *rig) {
		if got := r.s.Settings(); got != (Settings{AgentStartEnabled: true, ReleaseHours: 2}) {
			t.Fatalf("defaults = %+v", got)
		}
		for _, hours := range []int{-1, 169} {
			wantErr(t, r.s.SetSettings(Settings{ReleaseHours: hours}), ErrBadSettings)
		}
		want := Settings{AgentStartEnabled: false, ReleaseHours: 5}
		must(t, r.s.SetSettings(want))
		r.boot()
		if got := r.s.Settings(); got != want {
			t.Fatalf("after a restart = %+v", got)
		}
	})
}

func TestAFailedSaveIsReported(t *testing.T) {
	connected(t, func(r *rig) {
		blocked := r.path + tempSuffix
		must(t, os.Mkdir(blocked, 0o700))
		wantErr(t, r.s.Release(), ErrNotSaved)
		r.wantReleased(false)
		wantErr(t, r.s.SetSettings(Settings{AgentStartEnabled: true, ReleaseHours: 9}), ErrNotSaved)
		if got := r.s.Settings().ReleaseHours; got != 2 {
			t.Fatalf("release hours = %d", got)
		}
		// Switching agents off holds at once all the same.
		wantErr(t, r.s.SetSettings(Settings{AgentStartEnabled: false, ReleaseHours: 2}), ErrNotSaved)
		wantErr(t, r.s.Brew(context.Background(), "one", r.token("one"), true, "agent:x"), ErrAgentStartOff)
		wantErr(t, r.s.Problem(), ErrNotSaved)

		must(t, os.Remove(blocked))
		must(t, r.s.Release())
		must(t, r.s.Problem())
		must(t, os.Mkdir(blocked, 0o700))
		wantErr(t, r.s.Acquire(), ErrNotSaved)
		r.clock.Advance(3 * time.Second)
		r.wantReleased(false)
		must(t, os.Remove(blocked))
	})
}

func TestStateSurvivesTornWrite(t *testing.T) {
	connected(t, func(r *rig) {
		r.put("one", "two", "three").want(nil)
		must(t, os.WriteFile(r.path+tempSuffix, []byte(`{"version":1,"dia`), 0o600))
		r.boot()
		r.wantDial(false, "one", "two", "three")
		must(t, r.s.SetSettings(Settings{ReleaseHours: 3}))
		r.boot()
		r.wantDial(false, "one", "two", "three")
	})
}

func TestUnreadableStateFile(t *testing.T) {
	for name, data := range map[string]string{
		"empty":          "",
		"zeros":          "\x00\x00\x00\x00",
		"torn":           `{"version":1,"settings":{"agentSt`,
		"null":           "null",
		"no version":     "{}",
		"newer":          `{"version":2}`,
		"unknown field":  `{"version":1,"settings":{"agentStartEnabled":true,"releaseHours":2},"extra":1}`,
		"bad settings":   `{"version":1,"settings":{"agentStartEnabled":true,"releaseHours":-2}}`,
		"bad recipe":     `{"version":1,"settings":{"agentStartEnabled":true,"releaseHours":2},"dial":{"slots":[{"recipe":{"ID":"x"},"writtenAt":"2026-01-01T00:00:00Z"},null,null]}}`,
		"bad release":    `{"version":1,"settings":{"agentStartEnabled":true,"releaseHours":2},"release":{"since":"2026-01-01T00:00:00Z","until":"2036-01-01T00:00:00Z"}}`,
		"trailing bytes": `{"version":1,"settings":{"agentStartEnabled":true,"releaseHours":2}} x`,
	} {
		t.Run(name, func(t *testing.T) {
			service(t, func(r *rig) {
				for range 2 { // the second finds the name of the first taken
					must(t, os.WriteFile(r.path, []byte(data), 0o600))
					r.boot()
				}
				kept, err := filepath.Glob(r.path + ".damaged-*")
				must(t, err)
				if len(kept) != 2 {
					t.Fatalf("set aside: %q", kept)
				}
				for _, path := range kept {
					if got, err := os.ReadFile(path); err != nil || string(got) != data {
						t.Fatalf("%s = %q, %v", path, got, err)
					}
				}
				r.wantDial(false, "", "", "")
				wantErr(t, r.s.Problem(), ErrStateLost)
				for range 2 { // and it stays off after another restart
					if r.s.Settings().AgentStartEnabled {
						t.Fatal("agents may start a brew")
					}
					r.boot()
				}
			})
		})
	}
}

// A save fails, before or after the file was replaced, and is tried again. What
// was reported as saved then holds after a restart.
func TestAFailedSaveCanBeRetried(t *testing.T) {
	type failure func(r *rig) (repair func())
	failures := map[string]failure{
		"before the rename": func(r *rig) func() {
			must(r.T, os.Mkdir(r.path+tempSuffix, 0o700))
			return func() { must(r.T, os.Remove(r.path+tempSuffix)) }
		},
		"after the rename": func(r *rig) func() {
			r.s.afterRename = func() error { return errors.New("no sync") }
			return func() { r.s.afterRename = nil }
		},
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			for _, want := range []Settings{{false, 2}, {false, 9}, {true, 9}} {
				connected(t, func(r *rig) {
					must(t, r.s.SetSettings(Settings{true, 2}))
					repair := fail(r)
					wantErr(t, r.s.SetSettings(want), ErrNotSaved)
					wantErr(t, r.s.SetSettings(want), ErrNotSaved)
					repair()
					must(t, r.s.SetSettings(want))
					must(t, r.s.Problem())
					r.boot()
					if got := r.s.Settings(); got != want {
						t.Fatalf("after a restart = %+v, want %+v", got, want)
					}
				})
			}
			connected(t, func(r *rig) { // back to what it was
				must(t, r.s.SetSettings(Settings{true, 3}))
				repair := fail(r)
				wantErr(t, r.s.SetSettings(Settings{false, 3}), ErrNotSaved)
				repair()
				must(t, r.s.SetSettings(Settings{true, 3}))
				if got := r.s.Settings(); got != (Settings{true, 3}) {
					t.Fatalf("settings = %+v", got)
				}
				r.boot()
				if got := r.s.Settings(); got != (Settings{true, 3}) {
					t.Fatalf("after a restart = %+v", got)
				}
			})
			connected(t, func(r *rig) { // another save takes it along
				repair := fail(r)
				wantErr(t, r.s.SetSettings(Settings{false, 2}), ErrNotSaved)
				repair()
				must(t, r.s.Release())
				r.boot()
				if r.s.Settings().AgentStartEnabled {
					t.Fatal("agents are on again")
				}
			})
			connected(t, func(r *rig) {
				must(t, r.s.Release())
				repair := fail(r)
				wantErr(t, r.s.Acquire(), ErrNotSaved)
				wantErr(t, r.s.Acquire(), ErrNotSaved)
				repair()
				must(t, r.s.Acquire())
				r.boot()
				r.connect()
				r.wantReleased(false)
			})
			connected(t, func(r *rig) {
				repair := fail(r)
				wantErr(t, r.s.Release(), ErrNotSaved)
				r.wantReleased(false)
				repair()
				must(t, r.s.Release())
				r.boot()
				r.wantReleased(true)
			})
		})
	}
}

// A slow card does not keep agents on, also when it is busy with another save.
func TestAgentsAreOffBeforeTheDiskIsWritten(t *testing.T) {
	connected(t, func(r *rig) {
		held, release := r.holdWrite(1)
		hours := r.begin(func() error { return r.s.SetSettings(Settings{true, 9}) })
		<-held
		off := make(chan error, 1)
		go func() { off <- r.s.SetSettings(Settings{false, 9}) }()
		// It waits for a mutex, which synctest.Wait does not count as waiting.
		for i := 0; i < 1e7 && r.s.Settings().AgentStartEnabled; i++ {
			runtime.Gosched()
		}
		if r.s.Settings().AgentStartEnabled {
			t.Error("agents are on while the card is written")
		}
		release()
		hours.want(nil)
		must(t, <-off)
		if got := r.s.Settings(); got != (Settings{false, 9}) {
			t.Fatalf("settings = %+v", got)
		}
		r.boot()
		if got := r.s.Settings(); got != (Settings{false, 9}) {
			t.Fatalf("after a restart = %+v", got)
		}
	})
}

// A brew is begun at the machine while the release is being saved.
func TestReleaseLooksAgainAfterTheSave(t *testing.T) {
	connected(t, func(r *rig) {
		held, release := r.holdWrite(1)
		c := r.begin(r.s.Release)
		<-held
		r.setState(0x22)
		release()
		c.want(ErrBusy)
		r.wantReleased(false)
		r.boot()
		r.connect()
		r.wantReleased(false)
	})
}
