package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Settings are the owner's choices.
type Settings struct {
	AgentStartEnabled bool `json:"agentStartEnabled"` // agents may start a brew
	ReleaseHours      int  `json:"releaseHours"`      // how long a release lasts; 0 is until Acquire
}

const (
	defaultReleaseHours = 2
	maxReleaseHours     = 168
)

func (s Settings) valid() bool { return s.ReleaseHours >= 0 && s.ReleaseHours <= maxReleaseHours }

const (
	stateVersion = 1
	tempSuffix   = ".tmp"
)

// state is what the state file holds. What its pointers lead to never changes.
type state struct {
	Version  int           `json:"version"`
	Settings Settings      `json:"settings"`
	Dial     dialState     `json:"dial"`
	Release  *savedRelease `json:"release,omitempty"`
}

type dialState struct {
	Slots [3]*savedSlot `json:"slots"` // nil is unknown
	Stale bool          `json:"stale"`
	// AutoAfter is in the files of versions that switched the mode to write the
	// dials. It is read, because an unknown field is an error, and not used.
	AutoAfter bool `json:"autoAfter,omitempty"`
}

type savedSlot struct {
	Recipe    recipe.Recipe `json:"recipe"`
	WrittenAt time.Time     `json:"writtenAt"`
}

type savedRelease struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"` // zero is until Acquire
}

func parseState(data []byte) (state, error) {
	var st state
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&st); err != nil {
		return state{}, err
	}
	if _, err := d.Token(); err != io.EOF {
		return state{}, errors.New("bytes after the end")
	}
	if st.Version != stateVersion {
		return state{}, fmt.Errorf("version %d", st.Version)
	}
	if !st.Settings.valid() {
		return state{}, errors.New("settings out of range")
	}
	for i, slot := range st.Dial.Slots {
		if slot != nil && (slot.Recipe.ID == "" || len(slot.Recipe.Validate()) > 0) {
			return state{}, fmt.Errorf("slot %v holds no usable recipe", Slot(i))
		}
	}
	if r := st.Release; r != nil && !r.Until.IsZero() {
		if length := r.Until.Sub(r.Since); length <= 0 || length > maxReleaseHours*time.Hour {
			return state{}, errors.New("release out of range")
		}
	}
	return st, nil
}

// load reads the state file. Called by New only.
func (s *Service) load() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.state = state{Version: stateVersion, Settings: Settings{AgentStartEnabled: true, ReleaseHours: defaultReleaseHours}}
		return nil
	}
	if err == nil {
		if s.state, err = parseState(data); err == nil {
			return nil
		}
	}

	// The owner may have switched agents off, so without his word they are.
	slog.Error("the state file could not be read and is set aside", "reason", err)
	s.state = state{Version: stateVersion, Settings: Settings{ReleaseHours: defaultReleaseHours}}
	if err := s.setAside(); err != nil {
		return fmt.Errorf("core: could not set the unreadable state file aside: %w", err)
	}
	// The new file replaces the unreadable one in one step. Without either, the
	// next start would take this for a new installation and let agents brew.
	if err := s.write(s.state); err != nil {
		slog.Error("could not save the state", "reason", err)
		s.problem, s.unsaved = ErrNotSaved.because(err), true
		return nil
	}
	s.problem = ErrStateLost
	return nil
}

// setAside gives the state file a second name that is not taken.
func (s *Service) setAside() error {
	name := s.path + ".damaged-" + s.clock.Now().UTC().Format("20060102-150405")
	for i := 1; ; i++ {
		kept := name
		if i > 1 {
			kept = fmt.Sprintf("%s-%d", name, i)
		}
		err := os.Link(s.path, kept)
		if err == nil {
			return syncDir(s.path)
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
}

// write replaces the state file, so that a power cut leaves the old one or the
// new one.
func (s *Service) write(st state) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+tempSuffix, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err := os.Rename(s.path+tempSuffix, s.path); err != nil {
		return err
	}
	if s.afterRename != nil {
		if err := s.afterRename(); err != nil {
			return err
		}
	}
	return syncDir(s.path)
}

// syncDir makes a change of names in the file's directory last.
func syncDir(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// change edits the state, on disk first. After an error, which is ErrNotSaved,
// it is as before in memory. What the disk holds is not known then: the new file
// may be there but not synced. So the next change is written even if it changes
// nothing.
func (s *Service) change(edit func(*state)) error {
	s.disk.Lock()
	defer s.disk.Unlock()
	return s.changeOnDisk(edit)
}

// changeOnDisk is change for a caller that holds disk.
func (s *Service) changeOnDisk(edit func(*state)) error {
	s.mu.Lock()
	next := s.state
	s.mu.Unlock()
	edit(&next)
	s.mu.Lock()
	same := next == s.state && !s.unsaved
	s.mu.Unlock()
	if same {
		return nil
	}
	err := s.write(next)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		slog.Error("could not save the state", "reason", err)
		s.problem, s.unsaved = ErrNotSaved.because(err), true
		return s.problem
	}
	s.state, s.problem, s.unsaved = next, nil, false
	return nil
}

// insist is changeOnDisk for a change that holds even if it cannot be saved.
func (s *Service) insist(edit func(*state)) error {
	err := s.changeOnDisk(edit)
	if err != nil {
		s.mu.Lock()
		edit(&s.state)
		s.mu.Unlock()
	}
	return err
}

// Problem returns what is wrong with the saved state, for the page to show, or
// nil: ErrNotSaved if the last change could not be saved, or ErrStateLost if the
// file could not be read at the start. The next change that is saved clears it.
func (s *Service) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problem
}

// Settings returns the owner's choices.
func (s *Service) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.state.Settings
	if s.turningOff > 0 {
		settings.AgentStartEnabled = false
	}
	return settings
}

// SetSettings changes them. A release that is running keeps its end. After
// ErrNotSaved they are as before, except that agents stay switched off if that
// was asked for. That holds from the moment of the call, however slow the card.
func (s *Service) SetSettings(settings Settings) error {
	if !settings.valid() {
		return ErrBadSettings
	}
	off := !settings.AgentStartEnabled
	if off {
		s.mu.Lock()
		s.turningOff++
		s.mu.Unlock()
	}
	s.disk.Lock()
	defer s.disk.Unlock()
	err := s.changeOnDisk(func(st *state) { st.Settings = settings })
	if off {
		s.mu.Lock()
		s.state.Settings.AgentStartEnabled = false // also if it could not be saved
		s.turningOff--
		s.mu.Unlock()
	}
	if err != nil && off {
		return ErrNotSaved.saying("Brewing from agents is off, but this could not be saved to the memory card. It may be on again after a restart.").because(err)
	}
	return err
}

const (
	releaseCheck = time.Minute
	clockStep    = 2 * time.Second // a larger jump of the clock is no delay of ours
)

// Release lets go of the machine so that the official app can connect, until
// Acquire or for Settings.ReleaseHours. It is refused while a brew or a preset
// write is running, or a recipe may be loaded or pouring: Cancel would no longer
// reach the machine. Without the link it is not refused for that. While released it
// changes nothing.
//
// A Pi has no clock that runs without power. A release therefore ends after its
// length by the timer of the process it began in, whatever the clock says; if
// the clock is set meanwhile, the times shown and saved move with it. After a
// restart it ends at the saved time, or after its whole length if the clock has
// not come that far by then, because it may never be set. If the clock was wrong
// and the process restarts before it is set, the release can end early or late,
// but late by no more than its length.
func (s *Service) Release() error {
	o, err := s.begin(kindRelease)
	if err != nil {
		return err
	}
	defer s.end(o)
	if err := s.mayLetGo(); err != nil {
		return err
	}

	s.disk.Lock()
	defer s.disk.Unlock()
	if _, _, released := s.Released(); released {
		return nil
	}
	r := &savedRelease{Since: s.wall().UTC()}
	if hours := s.Settings().ReleaseHours; hours > 0 {
		r.Until = r.Since.Add(time.Duration(hours) * time.Hour)
	}
	if err := s.changeOnDisk(func(st *state) { st.Release = r }); err != nil {
		return err
	}
	if err := s.mayLetGo(); err != nil { // begun by hand while the card was written
		s.insist(func(st *state) { st.Release = nil }) // Problem and the log tell about an error
		return err
	}
	s.release(r, true)
	return nil
}

var errReleaseBrewing = ErrBusy.saying("The machine is brewing. Let go of it when it is done, or cancel first.")

// mayLetGo says why the machine must not be released now: a Cancel could not
// reach it afterwards. Without the link none can anyway, but the xBloom app
// might, so then it may.
//
// Loading counts too. The harmless one after connecting is no obstacle, because
// the owner hides it until a recipe has been sent on the connection. After that
// it is a real load, or the echo of a session start, which is over in a second.
func (s *Service) mayLetGo() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	why := s.inTheWay() // it brings the activity up to date
	st := s.owner.Status()
	switch {
	case s.activity != nil && s.activity.Outcome == Running:
		return errReleaseBrewing
	case st.Link != link.Connected:
		return nil
	case dangerous(st.Machine.State):
		return errReleaseBrewing
	case st.Machine.State == protocol.Armed:
		return ErrNotReady.saying("A recipe is loaded on the machine. Cancel it first, then let go of the machine.")
	case st.Machine.State == protocol.Loading:
		return ErrNotReady.saying("The machine is loading a recipe. Try again in a few seconds, or cancel it first.")
	}
	return why
}

// Acquire ends a release, or tries to connect now if there is none. After an
// error the machine is taken back all the same, but may be released again by a
// restart.
func (s *Service) Acquire() error {
	s.disk.Lock()
	defer s.disk.Unlock()
	return s.acquire()
}

// Released reports whether the machine is let go, since when, and when that
// ends by itself; a zero until is never.
func (s *Service) Released() (since, until time.Time, released bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.state.Release; r != nil {
		return r.Since, r.Until, true
	}
	return time.Time{}, time.Time{}, false
}

// acquire needs disk.
func (s *Service) acquire() error {
	if s.stopRelease != nil {
		s.stopRelease()
		s.stopRelease = nil
	}
	err := s.insist(func(st *state) { st.Release = nil })
	s.owner.Acquire()
	if err != nil {
		return ErrNotSaved.saying("The machine is taken back, but this could not be saved to the memory card. It may be let go again after a restart.").because(err)
	}
	return nil
}

// resumeRelease goes on with a saved release. Called by New only.
func (s *Service) resumeRelease() {
	if r := s.state.Release; r != nil {
		s.disk.Lock()
		defer s.disk.Unlock()
		s.release(r, false)
	}
}

// release lets go and keeps time. It needs disk, and wg above zero or New. The
// owner is given no end, because it would go by the clock.
func (s *Service) release(r *savedRelease, began bool) {
	s.owner.Release(time.Time{})
	ctx, stop := context.WithCancel(s.ctx)
	s.stopRelease = stop
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer stop()
		s.timeRelease(ctx, *r, began)
	}()
}

// wall is the clock on the wall, without the monotonic reading that hides from
// Sub that the clock was set.
func (s *Service) wall() time.Time { return s.clock.Now().Round(0) }

// timeRelease ends a release when its time has come. began says that it began in
// this process, and so by the clock as it is; see Release.
func (s *Service) timeRelease(ctx context.Context, r savedRelease, began bool) {
	timed := !r.Until.IsZero()
	left := r.Until.Sub(r.Since)
	for {
		nap := releaseCheck
		if timed {
			nap = min(nap, left)
			if !began {
				nap = min(nap, max(0, r.Until.Sub(s.wall())))
			}
		}
		before := s.wall()
		t := s.clock.NewTimer(nap)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
		left -= nap
		if step := s.wall().Sub(before) - nap; began && step.Abs() > clockStep {
			r.Since = r.Since.Add(step)
			if timed {
				r.Until = r.Until.Add(step)
			}
			s.moveRelease(ctx, r)
		}
		if timed && (left <= 0 || !began && !s.wall().Before(r.Until)) {
			s.disk.Lock()
			if ctx.Err() == nil { // else it was ended, and perhaps begun anew
				s.acquire() // Problem and the log tell about an error
			}
			s.disk.Unlock()
			return
		}
	}
}

func (s *Service) moveRelease(ctx context.Context, r savedRelease) {
	s.disk.Lock()
	defer s.disk.Unlock()
	if ctx.Err() == nil {
		s.insist(func(st *state) { st.Release = &r }) // Problem and the log tell about an error
	}
}
