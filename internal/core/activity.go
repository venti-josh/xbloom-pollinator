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
	Slots      [3]string // the names of the recipes, of a preset write
	Author     string
	Started    time.Time
	Ended      time.Time // zero while it is running
	Outcome    Outcome
	Detail     string // a sentence about the outcome, or ""
}

type activity struct {
	Activity
	brewing    bool          // the machine has reported it
	since      time.Time     // when it did
	shortest   time.Duration // from then to the end of the recipe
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

// startActivity returns nil if the operation has been cancelled. Cancel looks at
// the activity as it cancels, so one that began after that would never end.
func (s *Service) startActivity(o *operation, a Activity, st link.Status) *activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.ctx.Err() != nil {
		return nil
	}
	if last := s.activity; last != nil {
		// The machine is at rest, and the one who follows it may not have
		// noticed yet.
		s.judge(last, st)
		s.finishLocked(last, Unknown, "")
	}
	a.Started = s.clock.Now()
	s.activity = &activity{Activity: a, over: make(chan struct{})}
	return s.activity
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
		close(a.over)
	}
}

// cancelled ends the activity a call to Cancel was about.
func (s *Service) cancelled(a *activity, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		a.cancelling-- // the brew may go on, and end by itself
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

// judge ends a brew that was seen running if the status says how it ended. It
// needs mu.
//
// The machine says 0x24 when the coffee is ready, but that can be missed, and
// some reports have a brew end in 0x41. Both 0x41 and 0x01 also follow a brew
// that was stopped at the machine, so by themselves they count as done only if
// the recipe has had the time to run to its end.
func (s *Service) judge(a *activity, st link.Status) {
	if !a.brewing {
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
	case protocol.Idle, protocol.AutoSelector:
		switch {
		case a.cancelling > 0:
			s.finishLocked(a, Cancelled, "")
		case s.clock.Now().Sub(a.since) >= a.shortest:
			s.finishLocked(a, Done, "")
		default:
			s.finishLocked(a, Unknown, "The brew ended, but the machine did not confirm that it was finished.")
		}
	}
}

// follow watches a brew until it has ended. Every subscription begins with the
// status as it is, so an event that was missed is made up for by the next.
func (s *Service) follow(a *activity) {
	defer s.wg.Done()
	limit := s.clock.NewTimer(3*a.shortest + 10*time.Minute)
	defer limit.Stop()
	for {
		updates, unsubscribe := s.owner.Subscribe()
		heard := false
		for open := true; open; {
			var st link.Status
			select {
			case st, open = <-updates:
				if open {
					heard = true
					s.mu.Lock()
					s.judge(a, st)
					s.mu.Unlock()
				}
			case <-limit.C():
				s.finish(a, Unknown, "The machine never said that the brew had ended.")
			case <-s.ctx.Done():
				s.finish(a, Unknown, context.Cause(s.ctx).Error())
			case <-a.over:
				unsubscribe()
				return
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
