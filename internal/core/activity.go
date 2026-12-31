package core

import (
	"context"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Kind is a kind of activity.
type Kind string

const (
	KindBrew Kind = "brew"
	KindDial Kind = "dial"
)

// Outcome is how an activity ended.
type Outcome string

const (
	Running   Outcome = ""
	Done      Outcome = "done"
	Cancelled Outcome = "cancelled" // through this service
	LinkLost  Outcome = "link lost" // and what the machine did then is not known
	Refused   Outcome = "refused"   // by the machine, or stopped before it brewed
	Unknown   Outcome = "unknown"
)

// Activity is what this service is doing or did last. It is kept in memory only.
// What someone does at the machine is not in it.
type Activity struct {
	Kind       Kind
	RecipeID   string // of a brew
	RecipeName string
	Recipe     *recipe.Recipe // of a brew, as it was sent; not to be changed
	Revision   string         // of its file then
	Slots      [3]string      // the names of the recipes, of a preset write
	Author     string
	Started    time.Time
	Ended      time.Time // zero while it is running
	Outcome    Outcome
	// Detail is a sentence about the outcome, or "". While a brew is running it
	// is empty unless the machine says that it rests, too soon for a finished
	// brew: then it says that the machine may still be brewing.
	Detail string
}

type activity struct {
	Activity
	brewing    bool          // the machine has reported it
	since      time.Time     // when it did
	shortest   time.Duration // from then to the end of the recipe
	rested     time.Time     // since when the machine says it rests, or zero; see judge
	cancelling int           // calls to Cancel that run or succeeded
	over       chan struct{} // closed when it has ended
}

// Activity returns what the service is doing or did last, and false if it has
// done nothing yet. A brew goes on being followed after Brew has returned.
func (s *Service) Activity() (Activity, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activity == nil {
		return Activity{}, false
	}
	return s.activity.Activity, true
}

// LastCancel returns when a Cancel was last confirmed, or zero. It also stops what
// somebody started at the machine, which has no activity.
func (s *Service) LastCancel() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.confirmed
}

// startActivity fails if the operation has been cancelled: Cancel looks at the
// activity as it cancels, so one that began after that would never end. It also
// fails if the brew before may still be running, or its recipe loaded.
func (s *Service) startActivity(o *operation, a Activity) (*activity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.ctx.Err() != nil {
		return nil, context.Cause(o.ctx)
	}
	if err := s.inTheWay(); err != nil {
		return nil, err
	}
	a.Started = s.clock.Now()
	s.activity = &activity{Activity: a, over: make(chan struct{})}
	return s.activity, nil
}

func (s *Service) finish(a *activity, o Outcome, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishLocked(a, o, detail)
}

// finishLocked needs mu. The first outcome stays.
func (s *Service) finishLocked(a *activity, o Outcome, detail string) {
	if a.Outcome == Running {
		a.Outcome, a.Detail, a.Ended = o, detail, s.clock.Now()
		if o == LinkLost && a.brewing {
			s.lostPouring(true)
		}
		close(a.over)
	}
}

// cancelled ends the activity a call to Cancel was about.
func (s *Service) cancelled(a *activity, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		a.cancelling-- // the brew may go on, and end by itself
		s.judge(a, s.owner.Status())
	}
	switch {
	case err == nil:
		s.judge(a, s.owner.Status())
		s.finishLocked(a, Cancelled, "")
	case linkGone(err):
		s.finishLocked(a, LinkLost, ErrMayBeBrewing.Message)
	case !a.brewing:
		s.finishLocked(a, Unknown, ErrCancelUnconfirmed.Message)
	}
	// Otherwise the brew may be going on, and is still followed.
}

// judge takes in what the machine says about a brew that was seen running, and
// ends it if that is how it ended. It needs mu.
//
// The machine says 0x24 when the coffee is ready, but that can be missed, and
// some reports have a brew end in 0x41. Both 0x41 and 0x01 also follow a brew
// that was stopped at the machine. So by themselves they count as done only if
// the recipe has had the time to run to its end.
//
// Before that they put the brew in doubt: such a report can also be a stray one,
// and the machine then brews on, at first in silence. The activity goes on until
// the machine has rested for restHold, or a Cancel is confirmed, because its end
// lets others use the machine.
func (s *Service) judge(a *activity, st link.Status) {
	if !a.brewing || a.Outcome != Running {
		return
	}
	if st.Link != link.Connected {
		s.finishLocked(a, LinkLost, ErrMayBeBrewing.Message)
		return
	}
	switch st.Machine.State {
	case protocol.Done:
		s.finishLocked(a, Done, "")
	case protocol.Error:
		s.finishLocked(a, Refused, complaint(st.Machine.ErrorCode))
	case protocol.Idle, protocol.AutoSelector, protocol.Resting, protocol.Asleep:
		now := s.clock.Now()
		if a.rested.IsZero() {
			a.rested, a.Detail = now, errInDoubt.Message
		}
		switch {
		case a.cancelling > 0: // Cancel ends it once it is confirmed
		case a.rested.Sub(a.since) >= a.shortest:
			s.finishLocked(a, Done, "")
		case now.Sub(a.rested) >= restHold:
			s.finishLocked(a, Unknown, "The brew ended, but the machine did not confirm that it was finished.")
			a.Ended = a.rested
		}
	default:
		a.rested, a.Detail = time.Time{}, ""
	}
}

// restHold is how long a machine must rest before a brew that seems to have
// ended early is over. After 0x22 it can grind for about 20 s without a word.
const restHold = 30 * time.Second

var errInDoubt = ErrNotReady.saying("The machine may still be brewing. Wait half a minute, or cancel it.")

// unfinished returns the brew that was seen running and has not ended by the
// machine's present state, or nil. It needs mu.
func (s *Service) unfinished() *activity {
	a := s.activity
	if a == nil || !a.brewing {
		return nil
	}
	s.judge(a, s.owner.Status()) // follow may not have got there yet
	if a.Outcome != Running {
		return nil
	}
	return a
}

// follow watches a brew until it has ended. Every subscription begins with the
// status as it is, so an event that was missed is made up for by the next.
func (s *Service) follow(a *activity) {
	defer s.wg.Done()
	limit := s.clock.NewTimer(3*a.shortest + 10*time.Minute)
	defer limit.Stop()

	// hold goes off when the machine has rested for long enough since rested.
	var hold link.Timer
	var held <-chan time.Time
	var rested time.Time
	due := false
	judge := func(st link.Status) {
		s.mu.Lock()
		s.judge(a, st)
		since := a.rested
		s.mu.Unlock()
		if since.Equal(rested) {
			return
		}
		if hold != nil {
			hold.Stop()
		}
		hold, held, rested, due = nil, nil, since, false
		if !since.IsZero() {
			hold = s.clock.NewTimer(restHold)
			held = hold.C()
		}
	}
	defer func() {
		if hold != nil {
			hold.Stop()
		}
	}()

	for {
		updates, unsubscribe := s.owner.Subscribe()
		heard := false
		for open := true; open; {
			var st link.Status
			select {
			case st, open = <-updates:
				if open {
					heard = true
					judge(st)
				}
			case <-held:
				due = true
			case <-limit.C():
				s.finish(a, Unknown, "The machine never said that the brew had ended.")
			case <-s.ctx.Done():
				s.finish(a, Unknown, context.Cause(s.ctx).Error())
			case <-a.over:
				unsubscribe()
				return
			}
			// What has arrived is looked at first: it can be a Brewing.
			if due && len(updates) == 0 {
				due = false
				judge(s.owner.Status())
			}
		}
		if !heard { // the link's owner has stopped
			s.finish(a, LinkLost, ErrMayBeBrewing.Message)
			return
		}
	}
}

// grindTime is how long the machine can grind (docs/protocol.md, "Machine
// states").
const grindTime = 20 * time.Second

// shortest is how long a brew must have been running for its end to count as
// done without the machine saying so: the grinding, the water and the pauses
// between the pours. A machine that grinds faster can be done sooner, and that is
// then reported as not confirmed.
func shortest(r recipe.Recipe) time.Duration {
	seconds := 0.0
	if r.Grind > 0 {
		seconds = grindTime.Seconds()
	}
	for i, p := range r.Pours {
		seconds += float64(p.VolumeML) / p.FlowRate
		if i < len(r.Pours)-1 {
			seconds += float64(p.PauseS)
		}
	}
	return time.Duration(seconds * float64(time.Second))
}
