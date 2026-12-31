package core

import (
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// doubt is that a recipe may be loaded, about to start or pouring, though the
// machine may say that it rests. Its fields are under Service.mu.
type doubt struct {
	over   chan struct{} // closed when it is
	by     *operation    // the Brew that sent the recipe, or nil
	poured bool          // it may have begun to pour, so a rest has to hold
	lost   time.Time     // when the link was lost since then, or zero
	seen   bool          // it was seen to pour before that: it is no longer loaded
}

// MayBeLoaded reports whether a recipe may still be loaded or about to start,
// with nobody having confirmed otherwise. It can go on after the activity has
// ended, and whatever state the machine last reported. Meanwhile Brew and
// PutOnDial refuse, and Release does while the link is up. Without the link no
// Cancel gets through, so then the xBloom app may have the machine. Cancel is
// never refused for it.
//
// It is set just before a Brew sends the recipe, so also while an ordinary Brew
// loads and starts. A Brew that sees the machine brewing clears it, because from
// then on the activity tells, and after a lost link MayBePouring. After any other
// end of a Brew these clear it:
//   - A Cancel that the machine acknowledged, and after which it is at rest. If
//     it reports an error instead, such as no water, it stays set, because the
//     machine may go on with the recipe.
//   - The machine reporting that the coffee is ready, or a change to a resting
//     state, and still being in it. A report during that Brew or during a Cancel
//     does not count, so it comes after the last load, commit or cancel. If the
//     machine was seen brewing since, the rest must hold for 30 seconds, as for
//     an activity. That time may run during a Cancel, but not end there: if the
//     Cancel fails, it counts just after it. Going to rest or to sleep is a
//     resting state only for a machine that was seen brewing since: one with a
//     recipe loaded might do that too.
//
// The state from before never clears it, nor does time. A lost link leaves it
// set until the machine reports one of these states on the new connection. A
// machine that was switched off and on does so when it is connected again. What
// is only inferred from the handshake (link.Status.StateInferred) is not a
// report; if none comes, Cancel is the way out. But a machine that pours does not
// keep quiet for long, so if it was seen brewing an inferred rest that holds for
// the 30 seconds will do.
//
// A caller that shows both reads Activity first and MayBeLoaded second. The
// other way round, a Brew that ends unconfirmed in between looks as if nothing
// were loaded. For an activity of KindBrew they mean:
//   - running and true: loading, starting or being cancelled
//   - running and false: brewing, in doubt (see Activity.Detail), or the recipe
//     has not gone out yet
//   - ended and true: warn, and offer Cancel
//   - ended and false: nothing is known to be left of it
//
// It is kept in memory: after a restart of the service only the machine's state
// tells.
func (s *Service) MayBeLoaded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loaded != nil && !s.loaded.seen
}

// MayBePouring reports whether the link was lost while the machine brewed or was
// about to, so that it may still be pouring, and when the link was lost. It does
// not matter who began the brew. The machine may be connected again since, and
// may say that it rests. The same is refused as for MayBeLoaded, and the same
// ends it; a rest has to hold for the 30 seconds. If the brew was only about to
// begin, MayBeLoaded is true as well.
func (s *Service) MayBePouring() (since time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded == nil || s.loaded.lost.IsZero() {
		return time.Time{}, false
	}
	return s.loaded.lost, true
}

var (
	errMayBeLoaded  = ErrNotReady.saying("The last recipe may still be loaded or about to start. Cancel it, or check the machine.")
	errMayBePouring = ErrNotReady.saying("The link dropped while the machine was brewing, so it may still be pouring. Cancel it, or try again when it has rested for half a minute.")
)

// inTheWay returns why nothing new may be sent to a machine that says it rests,
// or nil. It needs mu.
func (s *Service) inTheWay() error {
	running := s.unfinished() // first: it can begin a doubt
	switch {
	case s.loaded != nil && !s.loaded.lost.IsZero():
		return errMayBePouring
	case s.loaded != nil:
		return errMayBeLoaded
	case running != nil:
		return errInDoubt
	}
	return nil
}

// lostPouring notes that the link has gone from a machine that brewed or was
// about to. seen says that it was seen to pour. It needs mu.
func (s *Service) lostPouring(seen bool) {
	if s.loaded == nil {
		s.loaded = &doubt{over: make(chan struct{})}
		if !s.closed { // otherwise Close may be waiting already
			updates, unsubscribe := s.owner.Subscribe()
			s.wg.Add(1)
			go s.watchLoaded(s.loaded, link.Status{}, true, updates, unsubscribe)
		}
	}
	s.loaded.poured, s.loaded.lost = true, s.clock.Now()
	s.loaded.seen = s.loaded.seen || seen
}

// watchLink looks for a link that is lost while the machine brews, whoever began
// that, until the service is closed. The activity knows only of a Brew's.
func (s *Service) watchLink() {
	defer s.wg.Done()
	var last link.Status
	for {
		updates, unsubscribe := s.owner.Subscribe()
		heard := false
		for open := true; open; {
			var st link.Status
			select {
			case <-s.ctx.Done():
				unsubscribe()
				return
			case st, open = <-updates:
			}
			if !open {
				break
			}
			heard = true
			// Since also tells of a loss that was missed.
			if last.Link == link.Connected && dangerous(last.Machine.State) && !st.Since.Equal(last.Since) {
				s.mu.Lock()
				s.lostPouring(last.Machine.State != protocol.AwaitingConfirm)
				s.mu.Unlock()
			}
			last = st
		}
		if !heard { // the link's owner has stopped
			return
		}
	}
}

// sendsRecipe notes that the recipe is about to go out. It does not if the operation
// has been cancelled: then nothing goes out, and the Cancel may be over.
func (s *Service) sendsRecipe(o *operation) {
	updates, unsubscribe := s.owner.Subscribe()
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.ctx.Err() != nil || s.loaded != nil {
		unsubscribe()
		return
	}
	s.loaded = &doubt{over: make(chan struct{}), by: o}
	s.wg.Add(1) // the operation is still counted, so Close is waiting
	go s.watchLoaded(s.loaded, link.Status{}, false, updates, unsubscribe)
}

// unload needs mu.
func (s *Service) unload() {
	if s.loaded != nil {
		close(s.loaded.over)
		s.loaded = nil
	}
}

// watchLoaded waits for the machine to say what became of the recipe, until d is
// over. The first status of updates counts only if last is known: otherwise it
// can be from before the last frame.
func (s *Service) watchLoaded(d *doubt, last link.Status, known bool, updates <-chan link.Status, unsubscribe func()) {
	defer s.wg.Done()
	defer func() { unsubscribe() }()

	var hold link.Timer
	var held <-chan time.Time
	release := func() {
		if hold != nil {
			hold.Stop()
		}
		hold, held = nil, nil
	}
	defer func() { release() }()

	// clear returns false if it is too early to tell. While that Brew or a Cancel
	// runs more frames can follow, and those judge for themselves. No other operation
	// sends anything while the recipe may be loaded.
	clear := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if d.by != nil && s.op == d.by || s.cancelling > 0 {
			return false
		}
		if s.loaded == d && finished(s.owner.Status().Machine.State) {
			s.unload()
		}
		return true
	}
	// poured says whether it may have begun to pour, after noting it if it has.
	poured := func(now bool) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		d.poured = d.poured || now
		return d.poured
	}
	due := false
	for {
		select {
		case <-d.over:
			return
		case <-s.ctx.Done():
			return
		case <-held:
			due = true
		case st, open := <-updates:
			if !open {
				if !known { // the link's owner has stopped
					return
				}
				release()
				due, known = false, false
				updates, unsubscribe = s.owner.Subscribe()
				continue
			}
			was, first := last, !known
			last, known = st, true
			if first || st.Machine.State == was.Machine.State && st.StateInferred == was.StateInferred && st.Since.Equal(was.Since) {
				continue // the weights or the note
			}
			release()
			due = false
			state := st.Machine.State
			brewed := poured(state == protocol.Brewing || state == protocol.Paused)
			switch state {
			case protocol.Done:
				if !st.StateInferred {
					clear()
				}
			case protocol.Idle, protocol.AutoSelector, protocol.Resting, protocol.Asleep:
				if !brewed {
					// Whether an armed machine can go to rest is not known.
					if !st.StateInferred && !sleeps(state) {
						clear()
					}
					continue
				}
				hold = s.clock.NewTimer(restHold)
				held = hold.C()
			}
		}
		if due && len(updates) == 0 { // what has arrived is looked at first
			due = false
			if !clear() {
				hold = s.clock.NewTimer(time.Second)
				held = hold.C()
			}
		}
	}
}
