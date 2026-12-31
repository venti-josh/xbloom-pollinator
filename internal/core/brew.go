package core

import (
	"context"
	"errors"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Brew loads a recipe and starts it. It returns nil once the machine has said
// that it is brewing, and only then. confirmed is a person's word that the cup
// and the water are in place, and token comes from BrewToken. A refusal uses the
// token up, except ErrNotConfirmed and, as a rule, those that say that the
// machine may still be brewing or have a recipe loaded. A Cancel since the token
// was asked for makes it ErrCancelled, and nothing is sent.
//
// Until the first frame of the load is sent, the end of ctx ends the call, also
// while a machine that sleeps is woken. After that the brew no longer depends on
// the caller: a closed browser tab must not leave the machine loaded or counting
// down. Cancel, Close and a lost link end it.
//
// Nothing here is ever repeated. If it is not clear what the machine did, that
// is what the error says.
func (s *Service) Brew(ctx context.Context, recipeID, token string, confirmed bool, author string) error {
	if !confirmed {
		return ErrNotConfirmed
	}
	seen, err := s.useToken(token, recipeID)
	if err != nil {
		return err
	}
	if err := s.mayStart(author); err != nil {
		return err
	}
	s.at("token used")
	o, err := s.beginBrew(seen)
	if err != nil {
		return err
	}
	defer s.end(o)
	// All that reads the memory card comes before the look at the machine, so
	// that nothing slow lies between that and the first frame.
	r, revision, err := s.recipeAt(recipeID)
	if err != nil {
		return ErrRecipeChanged.because(err)
	}
	if !seen.matches(r) {
		return ErrRecipeChanged
	}
	steps, err := protocol.LoadSteps(r)
	if err != nil {
		return ErrNoRecipe.saying("The machine cannot take this recipe.").because(err)
	}
	st, err := s.ready(ctx, o)
	if err != nil {
		return err
	}

	b := &brew{s: s, o: o, link: st, author: author}
	b.activity, err = s.startActivity(o, Activity{Kind: KindBrew, RecipeID: r.ID, RecipeName: r.Name, Recipe: &r, Revision: revision, Author: author})
	if err != nil {
		return err
	}
	if err := b.run(steps); err != nil {
		return b.fail(err)
	}
	s.watch(b.activity, r)
	return nil
}

type brew struct {
	s         *Service
	o         *operation
	link      link.Status // when it began
	author    string
	activity  *activity
	loads     bool // the recipe is about to go out, or has
	committed bool // commit was handed to the link
	refused   bool // the machine reported Error
}

// run returns nil when the machine has reported that it is brewing.
func (b *brew) run(steps []protocol.Step) error {
	// In two parts: a machine that was armed before says so again in answer to
	// the first frames, and Armed must mean this recipe.
	last := len(steps) - 1
	if err := b.send(b.o.ctx, steps[:last], nil, 0); err != nil {
		return err
	}
	// The first frames take about three seconds, and someone may have used the
	// machine meanwhile.
	if b.byHand() {
		return ErrStartedAtMachine
	}
	if sleeps(b.s.owner.Status().Machine.State) {
		return errNotAwake // the first frames would have woken it
	}
	b.loads = true
	b.s.sendsRecipe(b.o)
	var load sighting
	err := b.send(b.o.ctx, steps[last:], func(e protocol.Event) bool {
		load.see(e)
		return load.last == protocol.Armed || load.failure != 0
	}, protocol.ArmTimeout)
	if err != nil || load.last != protocol.Armed {
		return b.refusal(load, err)
	}

	// What was seen by this brew's own Sends is what allows commit and start.
	// The status can only forbid them, for something that came in between.
	switch st := b.s.owner.Status().Machine; {
	case st.State == protocol.Brewing:
		return nil // someone pressed the button on the machine
	case st.State == protocol.Armed || st.State == protocol.Loading: // Loading can arrive after Armed
	case st.State == protocol.Unknown && st.Raw == 0: // the link has gone, as send will say
	case st.State == protocol.Error:
		return b.refusal(sighting{failure: st.ErrorCode}, nil)
	default:
		return ErrNotAcknowledged.saying("The machine was used by hand while the recipe was loading.")
	}
	if err := b.s.mayStart(b.author); err != nil {
		return err
	}

	b.committed = true
	commit, err := b.press(protocol.Commit(), commitWait)
	if commit.brewing {
		return nil
	}
	if !errors.Is(err, link.ErrTimeout) {
		return b.refusal(commit, err)
	}

	// The machine did not begin by itself. Start is right only for one that is
	// counting down: sent into a running brew it aborts it.
	//
	// Two notifications can arrive swapped on Linux. Commit gives
	// AwaitingConfirm and then, often at once, what became of it. Swapped, the
	// last state alone would allow start:
	//   - Brewing or Error, AwaitingConfirm: the first has ended the wait above,
	//     whatever follows, so there is no start.
	//   - at rest, Done, Armed or a code this project does not know (it could
	//     mean brewing), AwaitingConfirm: the countdown may be over or still on.
	//     The first counts as doubt, so there is no start, and the machine is
	//     cancelled.
	//   - Loading, AwaitingConfirm: Loading belongs to the load, before commit,
	//     and does not stand in the way.
	// So a swap can cost a brew, which is then reported, but adds no start.
	if commit.last != protocol.AwaitingConfirm || commit.doubt {
		return ErrNotAcknowledged
	}
	switch b.s.owner.Status().Machine.State {
	case protocol.AwaitingConfirm:
	case protocol.Brewing:
		return nil // it began at the last moment
	default:
		return ErrNotAcknowledged
	}
	if err := b.s.mayStart(b.author); err != nil { // switched off during the wait
		return err
	}
	start, err := b.press(protocol.Start(), startWait)
	if start.brewing {
		return nil
	}
	return b.refusal(start, err)
}

// byHand reports whether the machine brews, or is about to, before it got this
// brew's recipe: someone at the machine began that.
func (b *brew) byHand() bool {
	return !b.loads && dangerous(b.s.owner.Status().Machine.State)
}

// sighting is what one Send saw of the machine's state.
type sighting struct {
	last    protocol.State
	brewing bool
	doubt   bool // something after which it may not be counting down
	failure int  // the code of an Error state
}

func (g *sighting) see(e protocol.Event) {
	if e.Kind != protocol.KindState {
		return
	}
	g.last = e.State
	switch e.State {
	case protocol.Brewing:
		g.brewing = true
	case protocol.Error:
		g.failure = e.ErrorCode
	case protocol.Loading, protocol.AwaitingConfirm:
	default:
		g.doubt = true
	}
}

// press sends commit or start and watches what comes of it. Each has one call,
// outside any loop. If the machine brews or refuses between this Send's turn on
// the owner's queue and the write, the frame is held back: ending the context
// does that, as nothing is written for a call whose context has ended. So the
// sighting counts, before the error.
//
// A known limit: what the machine reports after the caller's look at the status
// and before this Send has its turn is seen by nobody, and the frame goes out.
// The two follow each other directly, so that is a matter of microseconds. A
// start sent into a brew that began just then aborts it.
func (b *brew) press(frame []byte, wait time.Duration) (sighting, error) {
	ctx, cancel := context.WithCancel(b.o.ctx)
	defer cancel()
	var g sighting
	err := b.send(ctx, oneStep(frame), func(e protocol.Event) bool {
		g.see(e)
		if g.brewing || g.failure != 0 {
			cancel()
			return true
		}
		return false
	}, wait)
	return g, err
}

// send is the owner's Send, on the connection the brew began on and no other.
func (b *brew) send(ctx context.Context, steps []protocol.Step, wait func(protocol.Event) bool, timeout time.Duration) error {
	if !b.s.sameLink(b.link) {
		return link.ErrLinkLost
	}
	_, err := b.s.owner.Send(ctx, steps, wait, timeout)
	return err
}

// refusal says why there is no brew after a Send, and is never nil.
func (b *brew) refusal(g sighting, err error) error {
	switch {
	case g.failure != 0:
		b.refused = true
		return ErrRefused.saying(complaint(g.failure))
	case err != nil:
		return err
	}
	return ErrNotAcknowledged
}

// fail ends a brew that was not seen to run: it makes sure the machine is not
// left loaded or counting down, and says what happened.
func (b *brew) fail(err error) error {
	why := context.Cause(b.o.ctx)
	if linkGone(err) {
		return b.lost(err)
	}
	if errors.Is(why, ErrCancelled) {
		return ErrCancelled // Cancel tells the machine, and ends the activity
	}
	if errors.Is(err, ErrStartedAtMachine) || b.byHand() {
		// Nothing of ours is loaded, and a cancel would end theirs.
		b.s.finish(b.activity, Refused, ErrStartedAtMachine.Message)
		return ErrStartedAtMachine
	}
	if err == error(errNotAwake) && why == nil { // the recipe was not sent
		b.s.finish(b.activity, Refused, errNotAwake.Message)
		return err
	}

	var known *Error
	switch {
	case why != nil:
		known = ErrClosed.saying("The service is shutting down, so the brew was stopped.").because(err)
	case errors.As(err, &known):
	case b.committed:
		known = ErrNotAcknowledged.because(err)
	default:
		known = ErrNotAcknowledged.saying("The machine did not take the recipe.").because(err)
	}
	outcome := Refused
	if b.committed && !b.refused || why != nil {
		outcome = Unknown
	}
	stopped := link.ErrLinkLost
	if b.s.sameLink(b.link) {
		stopped = b.s.halt()
	}
	switch {
	case stopped == nil:
	case linkGone(stopped) && b.committed && !b.refused:
		return b.lost(stopped)
	default:
		known = known.saying(sentences(known.Message, "The machine did not confirm the cancel, so check that it is not loaded or counting down."))
	}
	b.s.finish(b.activity, outcome, known.Message)
	return known
}

// lost ends a brew whose link has gone. Nothing can be sent, and nothing is when
// the link is back.
func (b *brew) lost(err error) error {
	e := ErrLinkLost
	if b.committed {
		e = ErrMayBeBrewing
		b.s.mu.Lock()
		b.s.lostPouring(false)
		b.s.mu.Unlock()
	}
	b.s.finish(b.activity, LinkLost, e.Message)
	return e.because(err)
}

// Cancel stops whatever the machine is brewing or has loaded, also when someone
// started it at the machine. It interrupts a running Brew, after which that
// sends nothing more. It also voids every token there is, and those that are
// being made, whatever becomes of it: a brew that was asked for before it cannot
// start after it. It returns nil once the machine is known not to be loaded,
// counting down or brewing. A machine that then still reports a problem may go on
// once it has water or beans, so that is ErrCancelUnconfirmed too. If it only ended
// a Brew or PutOnDial that had sent no recipe to a machine at rest, nothing is
// loaded, whether the machine answers or not, unless it says meanwhile that it is
// doing something.
//
// It takes up to about ten seconds with a machine that does not answer. It does
// not stop because ctx ends: whoever asked for it still wants it. While
// PutOnDial sends its frames it returns ErrBusy, because half a set hangs the
// machine. Before that, and while PutOnDial waits for the memory card, it ends
// PutOnDial too.
func (s *Service) Cancel(_ context.Context) error {
	// Each change of the state arrives here, also between the Sends.
	updates, unsubscribe := s.owner.Subscribe()
	defer unsubscribe()
	used := false
	// inUse reports whether the machine has been anything but at rest so far.
	inUse := func() bool {
		for !used {
			select {
			case st, open := <-updates:
				used = !open || st.Link == link.Connected && !finished(st.Doing())
			default:
				return false
			}
		}
		return true
	}
	s.mu.Lock()
	s.cancels++
	switch {
	case s.closed:
		s.mu.Unlock()
		return ErrClosed
	case s.op != nil && s.op.sending:
		s.mu.Unlock()
		return ErrBusy.saying("Recipes are being written to the dials. Try again in a few seconds. If the machine is brewing, stop it at the machine.")
	case s.op != nil && s.op.kind != kindRelease:
		s.op.cancel(ErrCancelled)
	}
	atEase := s.inTheWay() == nil // first of all it ends a brew that is over, which is not cancelled
	// Once a Brew has sent its recipe, that may be loaded: see sendsRecipe.
	unsent := atEase && s.op != nil && s.op.kind != kindRelease && finished(s.owner.Status().Doing())
	a := s.activity
	if a != nil && a.Kind == KindBrew && a.Outcome == Running {
		a.cancelling++
	} else {
		a = nil
	}
	s.cancelling++
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.cancelling--
		s.mu.Unlock()
		s.wg.Done()
	}()

	err := s.halt()
	if errors.Is(err, link.ErrTimeout) && (!unsent || inUse()) {
		// A cancel that comes while the machine is arming does nothing, and it
		// arms afterwards. Unlike start, a cancel can be repeated.
		err = s.halt()
	}
	if unsent && !inUse() {
		err = nil
	}
	if a != nil {
		s.cancelled(a, err)
	}
	switch st := s.owner.Status().Machine; {
	case err == nil && st.State == protocol.Error:
		return ErrCancelUnconfirmed.saying("The cancel was sent, but the machine still reports a problem. " + complaint(st.ErrorCode))
	case err == nil:
		s.mu.Lock()
		s.confirmed = s.clock.Now()
		s.mu.Unlock()
		return nil
	case errors.Is(err, link.ErrNotConnected):
		return ErrMachineOff.saying("Not connected to the machine. If it is brewing, stop it at the machine.").because(err)
	}
	return ErrCancelUnconfirmed.because(err)
}

var cancelCode = commandCode(protocol.Cancel())

// halt sends cancel once and returns nil if the machine is then known to be
// neither loaded, nor counting down, nor brewing. A machine with nothing to
// cancel acknowledges and reports no state. That is believed at once, unless a
// recipe may be loaded (see MayBeLoaded) or a brew was seen running and has not
// ended: a resting state from before is then no answer. Only the
// acknowledgement and a state reported after it are, or one that still holds
// after the wait. In the end the machine must still be in such a state: it can
// arm right after it said that it rests.
func (s *Service) halt() error {
	s.mu.Lock()
	quick := s.inTheWay() == nil
	s.mu.Unlock()
	// That it rests or sleeps counts as a state, but not as an answer: it does not
	// say what became of a recipe.
	var acknowledged, reported bool
	atRest := func() bool { return harmless(s.owner.Status().Doing()) }
	_, err := s.owner.Send(context.Background(), oneStep(protocol.Cancel()), func(e protocol.Event) bool {
		switch {
		case e.Kind == protocol.KindState && sleeps(e.State):
		case e.Kind == protocol.KindState:
			reported = true
			return harmless(e.State) && (quick || acknowledged)
		case e.Kind == protocol.KindAck && e.Cmd == cancelCode:
			acknowledged = true
			return quick && atRest()
		}
		return false
	}, cancelWait)
	if errors.Is(err, link.ErrTimeout) && (acknowledged || quick && reported) && atRest() {
		err = nil
	}
	if err != nil {
		return err
	}
	if !quick {
		// The Send ends with the rest, before what follows in the same burst has
		// been taken in.
		settled := s.clock.NewTimer(settleWait)
		<-settled.C()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch st := s.owner.Status(); {
	case st.Link != link.Connected:
		return link.ErrLinkLost
	case finished(st.Doing()):
		s.unload()
	case st.Machine.State != protocol.Error:
		return link.ErrTimeout // not confirmed, and worth another cancel
	}
	return nil
}

// finished reports whether a machine in this state has nothing loaded or running.
// One that rests or sleeps does not say so itself: see link.Status.Doing, and
// watchLoaded, which has seen it rest for long enough.
func finished(s protocol.State) bool {
	switch s {
	case protocol.Idle, protocol.AutoSelector, protocol.Done, protocol.Resting, protocol.Asleep:
		return true
	}
	return false
}

// harmless reports whether halt can stop waiting: the machine is finished, or
// has a problem, which its caller tells about.
func harmless(s protocol.State) bool { return finished(s) || s == protocol.Error }

// dangerous reports whether the machine is brewing or counting down to it.
func dangerous(s protocol.State) bool {
	switch s {
	case protocol.AwaitingConfirm, protocol.Brewing, protocol.Paused:
		return true
	}
	return false
}

// watch follows a brew that is running, until its outcome is known.
func (s *Service) watch(a *activity, r recipe.Recipe) {
	s.mu.Lock()
	a.brewing, a.since, a.shortest = true, s.clock.Now(), shortest(r)
	s.unload() // the activity tells from here on
	s.mu.Unlock()
	s.wg.Add(1) // the operation is still counted, so Close is waiting
	go s.follow(a)
}
