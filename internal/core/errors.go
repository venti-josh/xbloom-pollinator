package core

// Error is a refusal or a failure. Its text is written for the person making
// coffee, and the page and agents show it as it is. Compare with errors.Is and
// the variables below: the text can say more than theirs.
type Error struct {
	Code    string // a short name for programs, such as "busy"
	Message string
	cause   error
}

func (e *Error) Error() string { return e.Message }

// Unwrap returns what lies behind it, for the log.
func (e *Error) Unwrap() error { return e.cause }

// Is reports whether target is the same kind of error.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// because returns e with a cause.
func (e *Error) because(cause error) *Error { return &Error{e.Code, e.Message, cause} }

// saying returns e with another text.
func (e *Error) saying(message string) *Error { return &Error{e.Code, message, e.cause} }

// The kinds of error.
var (
	ErrNotConfirmed  = &Error{Code: "not_confirmed", Message: "Check that the cup and the water are in place, then confirm."}
	ErrBadToken      = &Error{Code: "bad_token", Message: "This brew request was already used or is too old. Ask for the brew again."}
	ErrRecipeChanged = &Error{Code: "recipe_changed", Message: "The recipe has changed since you confirmed it. Look at it again, then brew."}
	// ErrNoRecipe is a recipe that is missing or cannot be brewed.
	ErrNoRecipe      = &Error{Code: "no_recipe", Message: "That recipe is not in the library."}
	ErrAgentStartOff = &Error{Code: "agent_start_off", Message: "Starting a brew from an agent is switched off in the settings."}
	ErrBusy          = &Error{Code: "busy", Message: "Something else is still running. Try again when it is finished."}
	// ErrMachineOff is a machine that is off, out of reach or released.
	ErrMachineOff = &Error{Code: "machine_off", Message: "The machine is off or asleep."}
	// ErrNotReady is a machine that is connected but not at rest.
	ErrNotReady = &Error{Code: "not_ready", Message: "The machine is not ready."}
	// ErrRefused is a machine that said no: no water or no beans.
	ErrRefused = &Error{Code: "refused", Message: "The machine refused to brew."}
	// ErrStartedAtMachine is a brew that someone began at the machine before the
	// recipe of ours was sent. Theirs is left alone.
	ErrStartedAtMachine = &Error{Code: "started_at_machine", Message: "Somebody started a brew at the machine, so this one was not started."}
	// ErrNotAcknowledged is a machine that did not do, or did not say, what it
	// was asked.
	ErrNotAcknowledged = &Error{Code: "not_acknowledged", Message: "The machine did not confirm that it is brewing."}
	ErrCancelled       = &Error{Code: "cancelled", Message: "The brew was cancelled."}
	// ErrLinkLost is a link lost before the brew was committed, or before any
	// preset was sent.
	ErrLinkLost = &Error{Code: "link_lost", Message: "Lost the link to the machine before the brew was started. The recipe may still be loaded: check the machine."}
	// ErrMayBeBrewing is a link lost at or after commit.
	ErrMayBeBrewing = &Error{Code: "may_be_brewing", Message: "Lost the link to the machine. The brew may be running: check the machine."}
	// ErrCancelUnconfirmed is a cancel the machine did not confirm, or one that
	// left it reporting a problem.
	ErrCancelUnconfirmed = &Error{Code: "cancel_unconfirmed", Message: "The machine did not confirm the cancel. Check it, and stop it there if it is still going."}
	// ErrPresetsNotSaved is a preset write that began and was not confirmed.
	// The dial is stale.
	ErrPresetsNotSaved = &Error{Code: "presets_not_saved", Message: "The machine did not confirm the recipes on the dials. If it shows RETRY, try turning it off and on. Then write all three again."}
	// ErrModeNotRestored comes after presets that were saved.
	ErrModeNotRestored = &Error{Code: "mode_not_restored", Message: "The recipes are on the dials, but the machine did not go back to Auto mode. Press its middle dial three times."}
	ErrBadSettings     = &Error{Code: "bad_settings", Message: "The release time must be from 0 to 168 hours."}
	// ErrNotSaved is a state file that could not be written. What was asked for
	// was not done, unless the text says so, but a restart may find it in the
	// file.
	ErrNotSaved = &Error{Code: "not_saved", Message: "Could not save this to the memory card. Try again."}
	// ErrStateLost is what Problem gives after an unreadable state file.
	ErrStateLost = &Error{Code: "state_lost", Message: "The saved settings could not be read. What is on the dials is unknown, and brewing from agents is switched off."}
	ErrClosed    = &Error{Code: "closed", Message: "The service is shutting down."}
)

// SlotsUnknownError is a preset write refused because nothing is known about
// some slots and no recipe was given for them.
type SlotsUnknownError struct{ Slots []Slot }

func (e *SlotsUnknownError) Error() string {
	names := ""
	for i, s := range e.Slots {
		switch {
		case i == 0:
		case i == len(e.Slots)-1:
			names += " and "
		default:
			names += ", "
		}
		names += s.String()
	}
	return "The three recipes are written together, and what is on " + names + " is unknown. Choose a recipe for " + names + " too."
}
