// Package recorder writes a record of every brew the machine makes, whoever
// started it. It only listens: it sends the machine nothing, nothing waits for
// it, and whatever goes wrong here ends at worst a record.
package recorder

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sort"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const (
	// behind is how much can wait while the memory card is slow: about three
	// minutes of weights.
	behind = 4096

	look      = time.Second      // how often a running brew is looked at
	saveEvery = 10 * time.Second // what a power cut can cost
	tryAgain  = time.Minute      // after a record could not be saved

	// restHold is how long the machine must rest before a brew is over that it did
	// not say was done: see core, which waits as long.
	restHold = 30 * time.Second
	// goneFor is how long a brew is kept open while the link is lost or the machine
	// reports a problem, as it may go on.
	goneFor = 10 * time.Minute
	longest = 30 * time.Minute // no brew takes nearly as long
	// swapped is how long after its beginning an Armed or AwaitingConfirm says
	// nothing about the next brew: on Linux it can arrive late.
	swapped = 3 * time.Second
)

const (
	whyStopped = "The Pi’s program was stopped during the brew."
	whyLost    = "The link to the machine was lost during the brew."
	whyPartway = "The brew was already running when the Pi first saw it."
	whySilent  = "The machine stopped without saying that the coffee was ready."
	whyLong    = "The machine never said that the brew had ended."
	whyMissed  = "The Pi couldn’t keep up, and a part of the brew was not recorded."
	whyBroken  = "Something went wrong on the Pi while this was recorded."
)

// Run records brews until ctx ends or the link's owner has stopped. A brew that is
// running then is saved as incomplete.
func Run(ctx context.Context, svc *core.Service, owner *link.Owner, store *brewlog.Store, clock link.Clock) {
	r := &recorder{svc: svc, store: store, clock: clock}
	heard, stop := owner.Listen(behind)
	defer stop()
	for {
		var timer link.Timer
		var due <-chan time.Time
		switch {
		case r.now != nil, r.unsaved != nil:
			timer = clock.NewTimer(max(0, r.next.Sub(clock.Now())))
			due = timer.C()
		}
		open := true
		select {
		case <-ctx.Done():
			open = false
			for more := true; more; { // what has come already
				select {
				case h, ok := <-heard:
					if more = ok; ok {
						r.guard(func() { r.hear(h) })
					}
				default:
					more = false
				}
			}
		case h, ok := <-heard:
			if open = ok; ok {
				r.guard(func() { r.hear(h) })
			}
		case <-due:
			r.guard(r.tick)
		}
		if timer != nil {
			timer.Stop()
		}
		if !open {
			r.guard(func() {
				switch b := r.now; {
				case b == nil:
					r.retry()
				case !b.rested.IsZero():
					r.end(brewlog.Incomplete, whyStopped, b.rested)
				default:
					r.end(brewlog.Incomplete, whyStopped, clock.Now())
				}
			})
			return
		}
	}
}

type recorder struct {
	svc   *core.Service
	store *brewlog.Store
	clock link.Clock

	stated  bool      // the machine has said its state on this connection
	now     *brew     // the one that runs, or nil
	next    time.Time // when to look at it, or to save again
	unsaved *brewlog.Record
	used    time.Time // when the core's activity of the last record of one started
}

// brew is one that is being recorded.
type brew struct {
	brewlog.Record
	began    time.Time // Started, with the clock that nobody sets
	activity time.Time // when the core's activity for it started, or zero
	saved    time.Time
	gap      string // why a part of it was not heard, or ""

	// Since when, or zero.
	lost, rested, failed time.Time
}

// guard keeps a fault in here from ending the program, and with it the link.
func (r *recorder) guard(f func()) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("could not record a brew", "panic", p, "stack", string(debug.Stack()))
			if b := r.now; b != nil {
				r.now = nil
				b.Outcome, b.Reason, b.Ended = brewlog.Incomplete, whyBroken, b.at(r.clock.Now())
				r.store.Put(b.Record)
			}
		}
	}()
	f()
}

// at is a time as the record has it: by the clock as it was when the brew began.
func (b *brew) at(t time.Time) time.Time { return b.Started.Add(t.Sub(b.began)) }

func (r *recorder) hear(h link.Heard) {
	if h.Missed > 0 {
		slog.Warn("the record of a brew has a gap", "missed", h.Missed)
		if r.now != nil {
			r.now.gap = whyMissed
		}
	}
	if h.Lost {
		r.stated = false
		if b := r.now; b != nil && b.lost.IsZero() {
			b.lost, b.gap = h.At, whyLost
		}
		return
	}
	e := h.Event
	// Awake again, which has no state code, says nothing of what the machine does.
	// The state in an acknowledgement counts only for want of a report.
	if e.HasState && (e.Raw != 0 || e.State == protocol.Asleep) && (e.Kind == protocol.KindState || !r.stated) {
		first := !r.stated
		r.stated = true
		if r.now == nil && brewing(e.State) {
			r.begin(h.At, first)
		}
		defer r.state(e, h.At) // after the sample
	}
	b := r.now
	if b == nil {
		return
	}
	ms := h.At.Sub(b.began).Milliseconds()
	switch e.Kind {
	case protocol.KindWaterWeight:
		b.Samples.Water = append(b.Samples.Water, brewlog.Reading{MS: ms, G: e.WaterG})
	case protocol.KindCupWeight:
		b.Samples.Cup = append(b.Samples.Cup, brewlog.Reading{MS: ms, G: e.CoffeeG})
	default:
		b.Samples.Events = append(b.Samples.Events, brewlog.Event{MS: ms, Code: e.Cmd, State: e.Raw, Data: h.Data})
	}
}

func brewing(s protocol.State) bool { return s == protocol.Brewing || s == protocol.Paused }

// begin starts a record. partway says that the machine brewed already when the
// link came up.
func (r *recorder) begin(at time.Time, partway bool) {
	r.retry() // the last chance of the one before
	r.unsaved = nil
	b := &brew{began: at, saved: at}
	b.Started, b.Outcome, b.Partway = at.Round(0), brewlog.Running, partway
	a, ok := r.svc.Activity()
	ours := ok && a.Kind == core.KindBrew && a.Outcome == core.Running
	if ok && a.Kind == core.KindBrew && a.Outcome == core.LinkLost {
		_, ours = r.svc.MayBePouring() // the core lost sight of it before it began
	}
	// The core can take a brew at the machine for its own going on, but one that has
	// a record is over.
	ours = ours && !a.Started.Equal(r.used)
	switch {
	case ours:
		r.used = a.Started
		b.activity, b.By, b.Recipe, b.Revision = a.Started, a.Author, a.Recipe, a.Revision
	case r.svc.MayBeLoaded(): // a dial, or what was sent and never confirmed
	case partway: // somebody's
		b.Dials = r.dials()
	default:
		b.By, b.Dials = brewlog.AtMachine, r.dials()
	}
	b.Record, _ = r.store.Create(b.Record) // the store says so on the page
	r.now, r.next = b, at.Add(look)
	r.store.Live(b.Record)
}

func (r *recorder) dials() (list []brewlog.Dial) {
	for i, slot := range r.svc.Dial().Slots {
		if slot.Known {
			list = append(list, brewlog.Dial{Dial: core.Slot(i).String(), Recipe: *slot.Snapshot})
		}
	}
	return list
}

// state takes in what the machine says it does while a brew is recorded.
func (r *recorder) state(e protocol.Event, at time.Time) {
	b := r.now
	if b == nil {
		return
	}
	b.lost = time.Time{}
	switch s := e.State; {
	case brewing(s):
		b.rested, b.failed, b.ErrorCode = time.Time{}, time.Time{}, 0
	case s == protocol.Done:
		r.end(brewlog.Finished, "", at)
	case s == protocol.Error:
		b.failed, b.ErrorCode = at, e.ErrorCode
	case s == protocol.Idle, s == protocol.AutoSelector, s == protocol.Resting, s == protocol.Asleep:
		if b.rested.IsZero() {
			b.rested = at
		}
	case s == protocol.Armed, s == protocol.AwaitingConfirm:
		if at.Sub(b.began) > swapped { // the next one is coming
			if b.rested.IsZero() {
				b.rested = at
			}
			if !r.over(true) {
				r.end(brewlog.Incomplete, whySilent, b.rested)
			}
		}
	}
}

func (r *recorder) tick() {
	b, now := r.now, r.clock.Now()
	if b == nil {
		r.retry()
		return
	}
	r.next = now.Add(look)
	a, _ := r.svc.Activity()
	if !b.activity.IsZero() && a.Started.Equal(b.activity) && a.Outcome == core.Refused && a.Detail == core.ErrStartedAtMachine.Message {
		// Somebody was quicker, and the core's recipe was not sent.
		b.activity, b.By, b.Recipe, b.Revision, b.Dials = time.Time{}, brewlog.AtMachine, nil, "", r.dials()
	}
	switch {
	case r.over(false):
	case !b.lost.IsZero() && now.Sub(b.lost) >= goneFor:
		r.end(brewlog.Incomplete, whyLost, b.lost)
	case !b.failed.IsZero() && now.Sub(b.failed) >= goneFor:
		r.end(brewlog.Failed, "", b.failed)
	case now.Sub(b.began) >= longest:
		r.end(brewlog.Incomplete, whyLong, now)
	default:
		b.Derived = brewlog.Derive(b.Samples, b.Partway)
		r.store.Live(b.Record)
		if now.Sub(b.saved) >= saveEvery {
			b.saved = now
			r.store.Put(b.Record) // the store says so on the page
		}
	}
}

// over ends a brew after which the machine rests, if it is clear what became of it
// or it has rested for long enough. held says that waiting is over.
func (r *recorder) over(held bool) bool {
	b := r.now
	if b.rested.IsZero() {
		return false
	}
	a, _ := r.svc.Activity()
	switch {
	case !b.failed.IsZero():
		r.end(brewlog.Failed, "", b.failed)
	case r.svc.LastCancel().After(b.began):
		r.end(brewlog.Cancelled, "", b.rested)
	case !b.activity.IsZero() && a.Started.Equal(b.activity) && a.Outcome == core.Done:
		r.end(brewlog.Finished, "", b.rested)
	case held || r.clock.Now().Sub(b.rested) >= restHold:
		r.end(brewlog.Incomplete, whySilent, b.rested)
	default:
		return false
	}
	return true
}

// end finishes the record. What came after its end, such as a cup being lifted, is
// left out.
func (r *recorder) end(outcome brewlog.Outcome, reason string, at time.Time) {
	b := r.now
	r.now = nil
	if reason == whySilent && b.gap != "" {
		reason = b.gap // it may have said so then
	}
	if reason == "" {
		switch {
		case b.Partway:
			reason = whyPartway
		default:
			reason = b.gap
		}
		if reason != "" && outcome == brewlog.Finished {
			outcome = brewlog.Incomplete
		}
	}
	b.Outcome, b.Reason, b.Ended = outcome, reason, b.at(at)
	last := at.Sub(b.began).Milliseconds()
	until := func(n int, ms func(int) int64) int {
		return sort.Search(n, func(i int) bool { return ms(i) > last })
	}
	s := &b.Samples
	s.Water = s.Water[:until(len(s.Water), func(i int) int64 { return s.Water[i].MS })]
	s.Cup = s.Cup[:until(len(s.Cup), func(i int) int64 { return s.Cup[i].MS })]
	s.Events = s.Events[:until(len(s.Events), func(i int) int64 { return s.Events[i].MS })]
	b.Derived = brewlog.Derive(b.Samples, b.Partway)
	slog.Info("recorded a brew", "id", b.ID, "outcome", string(outcome))
	r.unsaved = &b.Record
	r.store.Live(b.Record) // until it is saved
	r.retry()
}

// retry saves a record that has ended.
func (r *recorder) retry() {
	if r.unsaved == nil {
		return
	}
	if r.store.Put(*r.unsaved) == nil {
		r.unsaved = nil
	} else {
		r.next = r.clock.Now().Add(tryAgain)
	}
}
