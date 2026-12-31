// Package core is where every rule about the machine lives: what may start a
// brew, what is on the dial, and when the machine may be let go. The web page
// and the MCP server call it and add no rules of their own.
//
// The machine pours near-boiling water. Two frames can make it do so, commit
// and start, and only Brew sends them, each at most once.
package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

const (
	tokenLife = 2 * time.Minute
	maxTokens = 64 // the oldest goes first

	stateWait  = 5 * time.Second  // for a state, just after connecting
	commitWait = 8 * time.Second  // for a sign of the brew after commit
	startWait  = 10 * time.Second // the same after start
	cancelWait = 5 * time.Second
	settleWait = 200 * time.Millisecond // for an Armed right behind a rest
	presetWait = 5 * time.Second        // for one preset to be acknowledged, which took 0.5 s
	saveWait   = 10 * time.Second       // for the presets to be stored, which took 4.5 s
	loadWait   = 3 * time.Second        // for a Loading that follows a session start to end
)

// ownerAuthor is the one author who is not an agent.
const ownerAuthor = "owner"

// Service is the core. Its methods may be called from any goroutine.
//
// An author is "owner" or "agent:<name>"; anything else counts as an agent.
type Service struct {
	lib   *library.Library
	owner *link.Owner
	clock link.Clock
	path  string // of the state file

	ctx  context.Context // ends with Close, with ErrClosed as its cause
	stop context.CancelCauseFunc
	wg   sync.WaitGroup // operations, cancels and goroutines

	// disk is held to change the state, file and all, and is taken before mu.
	// Writing to a memory card can take seconds, and Cancel must not wait for
	// it: so mu is never held while writing, and Cancel never takes disk.
	disk        sync.Mutex
	stopRelease context.CancelFunc // ends the goroutine of a release; under disk
	afterRename func() error       // for tests: just before the directory is synced

	seam func(where string) // for tests: called at places where a Cancel can come in, or nil

	mu         sync.Mutex
	closed     bool
	op         *operation // the one that is running, or nil
	cancelling int        // calls to Cancel that are running
	cancels    uint64     // calls to Cancel so far; see token
	confirmed  time.Time  // when one last was confirmed
	activity   *activity  // the running one, or the last
	tokens     map[string]token
	order      []string // tokens by age, used ones included
	state      state    // replaced, never changed in place
	unsaved    bool     // the file may differ from state
	turningOff int      // calls that are switching agents off
	problem    error
	// loaded is there while a recipe may be loaded, about to start or pouring; see
	// MayBeLoaded.
	loaded *doubt
}

// New returns a service with the state saved at statePath, and lets go of the
// machine if it was released then. An unreadable state file is set aside; see
// Problem. The owner's Run is the caller's to start, and to end after Close.
func New(lib *library.Library, owner *link.Owner, statePath string, clock link.Clock) (*Service, error) {
	s := &Service{lib: lib, owner: owner, clock: clock, path: statePath, tokens: map[string]token{}}
	s.ctx, s.stop = context.WithCancelCause(context.Background())
	if err := s.load(); err != nil {
		return nil, err
	}
	s.resumeRelease()
	s.wg.Add(1)
	go s.watchLink()
	return s, nil
}

// Close ends everything the service does and returns when it has. A brew that
// is not running yet is cancelled; one that is goes on at the machine. A
// preset write is finished first, because half a set hangs the machine: that
// takes seconds, or at the worst under a minute. The link's owner must still be
// running.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop(ErrClosed)
	s.wg.Wait()
}

// operation is something that must have the machine to itself.
type operation struct {
	kind Kind
	// ctx carries a brew up to its first sign of brewing. Its cause is
	// ErrCancelled or ErrClosed. That of a preset write ends only through Cancel,
	// and not while sending.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// sending is true while a preset write sends its frames, when Cancel is
	// refused. Under Service.mu.
	sending bool
}

const kindRelease Kind = "release"

// begin claims the machine for an operation, until end.
func (s *Service) begin(kind Kind) (*operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.beginLocked(kind)
}

func (s *Service) beginLocked(kind Kind) (*operation, error) {
	switch {
	case s.closed:
		return nil, ErrClosed
	case s.op != nil && s.op.kind == KindBrew:
		return nil, ErrBusy.saying("A brew is being started. Wait for it, or cancel it.")
	case s.op != nil && s.op.kind == KindDial:
		return nil, ErrBusy.saying("Recipes are being written to the dials. Try again in a few seconds.")
	case s.op != nil:
		return nil, ErrBusy
	case s.cancelling > 0:
		return nil, ErrBusy.saying("A brew is being cancelled. Try again in a few seconds.")
	case kind != kindRelease && s.state.Release != nil:
		return nil, errReleased
	}
	o := &operation{kind: kind}
	parent := s.ctx
	if kind == KindDial {
		parent = context.Background()
	}
	o.ctx, o.cancel = context.WithCancelCause(parent)
	s.op = o
	s.wg.Add(1)
	return o, nil
}

func (s *Service) end(o *operation) {
	o.cancel(nil)
	s.mu.Lock()
	s.op = nil
	s.mu.Unlock()
	s.wg.Done()
}

// Underway returns the kind of a Brew or PutOnDial that has not returned, or "".
// Its activity begins later, once the machine is awake and ready.
func (s *Service) Underway() Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.op == nil || s.op.kind == kindRelease {
		return ""
	}
	return s.op.kind
}

func (s *Service) at(where string) {
	if s.seam != nil {
		s.seam(where)
	}
}

// token is a person's consent to one brew.
type token struct {
	recipe  string // the ID
	content []byte
	until   time.Time
	cancels uint64 // Service.cancels when it was asked for: a later Cancel voids it
}

var (
	errCancelledSince = ErrCancelled.saying("Somebody pressed Cancel after this was confirmed. Confirm it again.")
	errCancelledFirst = ErrCancelled.saying("Somebody pressed Cancel just now. Ask for the brew again.")
)

// beginBrew is begin for a brew with the consent t. The two are looked at
// together: a Cancel comes before, and voids t, or after, and finds the
// operation.
func (s *Service) beginBrew(t token) (*operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.cancels != s.cancels {
		return nil, errCancelledSince
	}
	return s.beginLocked(KindBrew)
}

// BrewToken returns what Brew asks for: a random text that is good for one brew
// of this recipe, as it is now, within two minutes and until the next Cancel. It
// fails with ErrCancelled if a Cancel comes while it reads the recipe.
func (s *Service) BrewToken(recipeID string) (string, error) {
	s.mu.Lock()
	cancels := s.cancels
	s.mu.Unlock()
	r, err := s.recipe(recipeID)
	if err != nil {
		return "", err
	}
	if why := r.NoBrew(); why != "" {
		return "", ErrNoRecipe.saying(why)
	}
	s.at("read")
	name := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancels != s.cancels {
		return "", errCancelledFirst
	}
	if len(s.order) == maxTokens {
		delete(s.tokens, s.order[0])
		s.order = append(s.order[:0], s.order[1:]...)
	}
	s.order = append(s.order, name)
	s.tokens[name] = token{r.ID, r.YAML(), s.clock.Now().Add(tokenLife), cancels}
	return name, nil
}

// useToken takes a token, whatever comes of it. Only if the machine says it rests
// and the brew before may still be running, or its recipe loaded, is the token
// left for another try.
func (s *Service) useToken(name, recipeID string) (token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[name]
	ok = ok && t.recipe == recipeID && s.clock.Now().Before(t.until)
	if ok && t.cancels != s.cancels {
		delete(s.tokens, name)
		return token{}, errCancelledSince
	}
	st := s.owner.Status()
	if ok && s.op == nil && s.cancelling == 0 && (atRest(st) == nil || sleeps(st.Machine.State)) {
		if err := s.inTheWay(); err != nil {
			return token{}, err
		}
	}
	delete(s.tokens, name)
	if !ok {
		return token{}, ErrBadToken
	}
	return t, nil
}

func (t token) matches(r recipe.Recipe) bool {
	return t.recipe == r.ID && bytes.Equal(t.content, r.YAML())
}

// recipe returns a recipe the machine can take.
func (s *Service) recipe(id string) (recipe.Recipe, error) {
	r, _, err := s.recipeAt(id)
	return r, err
}

// recipeAt is recipe with the revision of its file.
func (s *Service) recipeAt(id string) (r recipe.Recipe, revision string, err error) {
	e, err := s.lib.Get(id)
	if err = usable(id, e, err); err != nil {
		return recipe.Recipe{}, "", err
	}
	return e.Recipe, e.Revision, nil
}

// usable says why a recipe can't be used, if so.
func usable(id string, e library.Entry, err error) error {
	switch {
	case errors.Is(err, library.ErrNotFound), errors.Is(err, library.ErrBadID):
		return ErrNoRecipe.because(err)
	case err != nil:
		return ErrNoRecipe.saying("That recipe could not be read.").because(err)
	case e.ParseError != "":
		return ErrNoRecipe.saying(fmt.Sprintf("The recipe file %q could not be understood. Correct it first.", id))
	case len(e.Problems) > 0:
		return ErrNoRecipe.saying(fmt.Sprintf("The recipe %q has to be corrected first. %s", e.Recipe.Name, e.Problems[0].Message))
	}
	return nil
}

// mayStart applies the owner's switch.
func (s *Service) mayStart(author string) error {
	if author != ownerAuthor && !s.Settings().AgentStartEnabled {
		return ErrAgentStartOff
	}
	return nil
}

var errReleased = ErrMachineOff.saying("The machine has been let go for the xBloom app. Take it back first.")

// ready returns the status of a machine at rest, or why nothing can be sent to
// it. Just after connecting the state can be unknown for a moment, and it waits
// for that. A machine that sleeps is woken, unless a recipe may be loaded or a
// brew running.
func (s *Service) ready(ctx context.Context, o *operation) (link.Status, error) {
	updates, unsubscribe := s.owner.Subscribe()
	defer unsubscribe()
	limit := s.clock.NewTimer(stateWait)
	defer limit.Stop()
	for {
		var st link.Status
		open, timeout := true, false
		select {
		case st, open = <-updates:
		case <-limit.C():
			st, timeout = s.owner.Status(), true
		case <-ctx.Done():
		case <-o.ctx.Done():
		case <-s.ctx.Done():
		}
		if why := s.over(ctx, o); why != nil {
			return st, why
		}
		switch {
		case !open:
			return st, ErrMachineOff
		case st.Link == link.Connected && st.Machine.State == protocol.Unknown && !timeout:
		case st.Link == link.Connected && sleeps(st.Machine.State):
			s.mu.Lock()
			err := s.inTheWay()
			s.mu.Unlock()
			if err != nil {
				return st, err
			}
			return s.wake(ctx, o, st)
		default:
			return st, atRest(st)
		}
	}
}

// atRest says what stands in the way of using the machine. One that sleeps has to
// be woken first; see ready.
func atRest(st link.Status) error {
	switch st.Link {
	case link.Connected:
	case link.Connecting:
		return ErrMachineOff.saying("Not connected to the machine yet. Try again in a few seconds.")
	case link.Released, link.Releasing:
		return errReleased
	default:
		return ErrMachineOff
	}
	switch st.Machine.State {
	case protocol.Idle, protocol.AutoSelector:
		return nil
	case protocol.Resting, protocol.Asleep:
		return errNotAwake
	case protocol.Armed:
		return ErrNotReady.saying("A recipe is already loaded: cancel it first.")
	case protocol.Loading:
		return ErrNotReady.saying("A recipe is being loaded. Wait a moment, or cancel it.")
	case protocol.AwaitingConfirm:
		return ErrNotReady.saying("The machine is about to brew: wait for it, or cancel it first.")
	case protocol.Brewing, protocol.Paused:
		return ErrNotReady.saying("The machine is brewing. Wait until it is done.")
	case protocol.Done:
		return ErrNotReady.saying("The coffee is ready. Lift the cup first.")
	case protocol.SavingPresets:
		return ErrNotReady.saying("The machine is saving the dials. If it shows RETRY, try turning it off and on.")
	case protocol.PresetsSaved:
		return ErrNotReady.saying("The machine has just saved the dials. Try again in a few seconds.")
	case protocol.Error:
		return ErrNotReady.saying(complaint(st.Machine.ErrorCode) + " Clear the message there first.")
	}
	return ErrNotReady.saying("The machine has not said what it is doing. Check it, then try again.")
}

// complaint words an error state (docs/protocol.md, "Machine states").
func complaint(code int) string {
	switch code {
	case 0x0C:
		return "The machine is out of water. Look at its screen before you refill it: it may go on with the brew."
	case 0x0F:
		return "The machine is out of beans. Look at its screen before you refill them: it may go on with the brew."
	}
	return "The machine reports a problem. Look at its screen."
}

// sameLink reports whether the connection of an earlier status is still up. A
// Send could otherwise go out on the next one.
func (s *Service) sameLink(then link.Status) bool {
	now := s.owner.Status()
	return now.Link == link.Connected && now.Since.Equal(then.Since)
}

func linkGone(err error) bool {
	return errors.Is(err, link.ErrLinkLost) || errors.Is(err, link.ErrNotConnected)
}

func oneStep(frame []byte) []protocol.Step { return []protocol.Step{{Frame: frame}} }

// commandCode is the code a frame's acknowledgement carries.
func commandCode(frame []byte) uint16 {
	f, _ := protocol.Decode(frame)
	return f.Cmd
}

// sentences joins what is not empty.
func sentences(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}
