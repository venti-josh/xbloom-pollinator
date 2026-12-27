package core

import (
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// MayBeLoaded reports whether a recipe that this service sent may still be
// loaded or about to start, with nobody having confirmed otherwise. It can go on
// after the activity has ended, and whatever state the machine last reported.
// Meanwhile Brew, PutOnDial and Release refuse. Cancel always works.
//
// It is set just before a Brew sends the recipe, so also while an ordinary Brew
// loads and starts. A Brew that sees the machine brewing clears it, because from
// then on the activity tells. After any other end of a Brew these clear it:
//   - A Cancel that the machine acknowledged, and after which it is at rest. If
//     it reports an error instead, such as no water, it stays set, because the
//     machine may go on with the recipe.
//   - The machine reporting that the coffee is ready, or a change to a resting
//     state, and still being in it. A report during that Brew or during a Cancel
//     does not count, so it comes after the last load, commit or cancel. If the
//     machine was seen brewing since, the rest must hold for 30 seconds, as for
//     an activity. That time may run during a Cancel, but not end there: if the
//     Cancel fails, it counts just after it.
//
// The state from before never clears it, nor does time. A lost link leaves it
// set until the machine reports one of these states on the new connection. A
// machine that was switched off and on does so when it is connected again. What
// is only inferred from the handshake (link.Status.StateInferred) is not a
// report; if none comes, Cancel is the way out.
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
	return s.loaded != nil
}

var errMayBeLoaded = ErrNotReady.saying("The last recipe may still be loaded or about to start. Cancel it, or check the machine.")

// inTheWay returns why nothing new may be sent to a machine that says it rests,
// or nil. It needs mu.
func (s *Service) inTheWay() error {
	switch {
	case s.loaded != nil:
		return errMayBeLoaded
	case s.unfinished() != nil:
		return errInDoubt
	}
	return nil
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
	s.loaded = make(chan struct{})
	s.wg.Add(1) // the operation is still counted, so Close is waiting
	go s.watchLoaded(o, s.loaded, updates, unsubscribe)
}

// unload needs mu.
func (s *Service) unload() {
	if s.loaded != nil {
		close(s.loaded)
		s.loaded = nil
	}
}

// watchLoaded waits for the machine to say what became of the recipe that o
// sent, until loaded is closed.
func (s *Service) watchLoaded(o *operation, loaded chan struct{}, updates <-chan link.Status, unsubscribe func()) {
	defer s.wg.Done()
	defer func() { unsubscribe() }()

	// The first status of a subscription can be from before the last frame.
	last, known := link.Status{}, false
	brewed := false // seen brewing since the recipe went out
	var hold link.Timer
	var held <-chan time.Time
	release := func() {
		if hold != nil {
			hold.Stop()
		}
		hold, held = nil, nil
	}
	defer func() { release() }()

	// clear returns false if it is too early to tell. While o or a Cancel runs
	// more frames can follow, and those judge for themselves. No other operation
	// sends anything while the recipe may be loaded.
	clear := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.op == o || s.cancelling > 0 {
			return false
		}
		if s.loaded == loaded && finished(s.owner.Status().Machine.State) {
			s.unload()
		}
		return true
	}
	due := false
	for {
		select {
		case <-loaded:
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
			if st.StateInferred {
				continue
			}
			switch st.Machine.State {
			case protocol.Brewing, protocol.Paused:
				brewed = true
			case protocol.Done:
				clear()
			case protocol.Idle, protocol.AutoSelector:
				if !brewed {
					clear()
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
