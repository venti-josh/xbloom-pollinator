package protocol

import (
	"fmt"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// SavePresets returns the frames that write the dial presets A, B and C. The
// machine stores them together: send all three, each after the acknowledgement of
// the one before (docs/protocol.md, "Dial presets"), or it stays stuck saving. A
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
