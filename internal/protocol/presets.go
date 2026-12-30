package protocol

import (
	"fmt"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// The waits of a preset write (docs/protocol.md, "Dial presets"). The sequence
// is SessionStart, SetMode(false), wait for Idle, PresetSettle, the three
// frames of SavePresets PresetGap apart, wait for PresetsSaved and then Idle,
// SetMode(true).
const (
	PresetSettle = time.Second
	PresetGap    = 500 * time.Millisecond
)

// SavePresets returns the frames that write the dial presets A, B and C. The
// machine stores them together: send all three, or it stays stuck saving. A
// preset does not carry the dose, only the ratio.
func SavePresets(a, b, c recipe.Recipe) ([][]byte, error) {
	frames := make([][]byte, 3)
	for slot, r := range []recipe.Recipe{a, b, c} {
		if err := check(r); err != nil {
			return nil, fmt.Errorf("preset %c: %w", 'A'+slot, err)
		}
		frames[slot] = presetFrame(byte(slot), true, r)
	}
	return frames, nil
}

// presetFrame writes one slot: 0, 1 or 2. r must be valid.
func presetFrame(slot byte, scale bool, r recipe.Recipe) []byte {
	// The low half is the cup type, the high half the scale.
	flags := byte(0x02) // the Omni dripper
	if r.Cup == recipe.OtherCup {
		flags = 0x05
	}
	if scale {
		flags |= 0x10
	}
	return command(TypeDial, cmdPreset, append([]byte{slot, flags}, recipeData(r)...)...)
}
