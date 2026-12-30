package core

import (
	"context"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

var (
	errNotAwake   = ErrNotReady.saying("The machine did not wake. Wake it at the machine, then try again.")
	errLostWaking = ErrLinkLost.saying("Lost the link to the machine while waking it. No recipe was sent.")
)

// wakeUp is what the link sends on a new connection, with the same pauses.
var wakeUp = []protocol.Step{
	{Frame: protocol.SessionStart(), Wait: 500 * time.Millisecond},
	{Frame: protocol.StatusQuery(), Wait: 2 * time.Second},
}

// sleeps reports whether the machine was left alone and has gone to rest, or to
// sleep. That is no permission to send it anything but what wakes it: what it is
// doing is known only when it is awake.
func sleeps(s protocol.State) bool { return s == protocol.Resting || s == protocol.Asleep }

// over says why an operation that has sent no recipe has to end, or nil.
func (s *Service) over(ctx context.Context, o *operation) error {
	switch {
	case o.ctx.Err() != nil:
		why := context.Cause(o.ctx)
		if o.kind == KindBrew && why == error(ErrCancelled) {
			return ErrCancelled.saying("The brew was cancelled. No recipe was sent.")
		}
		return why
	case s.ctx.Err() != nil:
		return ErrClosed
	case ctx.Err() != nil:
		return ErrCancelled.saying("The request was dropped before any recipe was sent.").because(ctx.Err())
	}
	return nil
}

// wake wakes a machine that sleeps, for an operation that is about to write to
// it, and returns its status once it has reported that it is ready. It sends the
// two frames once. Whatever else the machine says it is doing, at any moment
// meanwhile, is a refusal. Only Loading is waited out: a session start can bring
// it about, for a second.
func (s *Service) wake(ctx context.Context, o *operation, asleep link.Status) (link.Status, error) {
	// Each change of the state arrives here, so none is missed during the Send.
	updates, unsubscribe := s.owner.Subscribe()
	defer unsubscribe()
	if !s.sameLink(asleep) {
		return asleep, errLostWaking.because(link.ErrLinkLost)
	}
	sending, stop := context.WithCancel(o.ctx)
	defer stop()
	defer context.AfterFunc(ctx, stop)()
	defer context.AfterFunc(s.ctx, stop)()
	_, err := s.owner.Send(sending, wakeUp, nil, 0)
	if why := s.over(ctx, o); why != nil {
		return asleep, why
	}
	switch {
	case linkGone(err):
		return asleep, errLostWaking.because(err)
	case err != nil:
		return asleep, errNotAwake.because(err)
	}

	limit := s.clock.NewTimer(stateWait)
	defer limit.Stop()
	last, due := asleep, false
	for {
		if len(updates) == 0 { // what has arrived is looked at first
			switch state := last.Machine.State; {
			case takesRecipe(state) && !last.StateInferred:
				return last, nil
			case due && state == protocol.Loading:
				return last, atRest(last)
			case due:
				return last, errNotAwake
			}
		}
		select {
		case st := <-updates:
			// Every loss of the link arrives here. A closed channel gives a status
			// that is not connected either.
			if st.Link != link.Connected {
				return st, errLostWaking.because(link.ErrLinkLost)
			}
			if state := st.Machine.State; !takesRecipe(state) && !sleeps(state) && state != protocol.Loading {
				return st, atRest(st)
			}
			last = st
		case <-limit.C():
			due = true
		case <-ctx.Done():
		case <-o.ctx.Done():
		case <-s.ctx.Done():
		}
		if why := s.over(ctx, o); why != nil {
			return last, why
		}
	}
}

// takesRecipe is a state in which the machine takes a recipe.
func takesRecipe(s protocol.State) bool { return s == protocol.Idle || s == protocol.AutoSelector }
