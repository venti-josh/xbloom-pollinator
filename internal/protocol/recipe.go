package protocol

import (
	"encoding/binary"
	"errors"
	"math"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Step is one frame of a sequence and how long to wait after writing it.
type Step struct {
	Frame []byte
	Wait  time.Duration
}

// ArmTimeout is how long to wait, after the last step of LoadSteps, for the
// machine to report Armed (docs/protocol.md, "Loading a recipe").
const ArmTimeout = 10 * time.Second

// LoadSteps returns the sequence that loads r and arms the machine, with the
// documented waits. It never starts a brew.
func LoadSteps(r recipe.Recipe) ([]Step, error) {
	if err := check(r); err != nil {
		return nil, err
	}
	if why := r.NoBrew(); why != "" {
		return nil, errors.New(why)
	}
	// No bypass water: its volume and temperature are zero.
	dose := append(make([]byte, 8), byte(r.DoseG), 0, 0, 0)
	// 110.0 and 90.0, the values in the captured loads.
	cup := binary.LittleEndian.AppendUint32(nil, math.Float32bits(110))
	cup = binary.LittleEndian.AppendUint32(cup, math.Float32bits(90))
	cmd := cmdRecipe
	if r.Grind == 0 {
		cmd = cmdRecipeNoGrind
	}
	return []Step{
		{SessionStart(), 500 * time.Millisecond},
		{StatusQuery(), 2 * time.Second}, // a new connection does not arm if rushed
		{command(TypeCommand, cmdDose, dose...), 400 * time.Millisecond},
		{command(TypeCommand, cmdCup, cup...), 400 * time.Millisecond},
		{command(TypeCommand, cmd, recipeData(r)...), 0},
	}, nil
}

// LoadFrames returns the frames of LoadSteps. A caller writing them to a
// machine needs the waits too.
func LoadFrames(r recipe.Recipe) ([][]byte, error) {
	steps, err := LoadSteps(r)
	if err != nil {
		return nil, err
	}
	frames := make([][]byte, len(steps))
	for i, s := range steps {
		frames[i] = s.Frame
	}
	return frames, nil
}

// check refuses a recipe the machine cannot take, with a *recipe.InvalidError.
func check(r recipe.Recipe) error {
	if problems := r.Validate(); len(problems) > 0 {
		return &recipe.InvalidError{Problems: problems}
	}
	return nil
}

const (
	noGrind      = 0xFE // a literal 0 would grind at the finest setting
	maxSegmentML = 127
)

// recipeData is the recipe payload without its leading 01: the length of the
// pour segments, the segments, the grind and the ratio. r must be valid
// (docs/protocol.md, "Recipe payload").
func recipeData(r recipe.Recipe) []byte {
	var segments []byte
	total := 0
	for i, p := range r.Pours {
		pattern, agitation := patternBytes(p)
		ml := p.VolumeML
		total += ml
		for ; ml > maxSegmentML; ml -= maxSegmentML {
			segments = append(segments, maxSegmentML, byte(p.TempC), pattern, agitation)
		}
		var rpm byte // on the first pour only
		if i == 0 {
			rpm = byte(r.RPM)
		}
		// The pause is sent as 256 minus the seconds, so 0 stays 0.
		segments = append(segments, byte(ml), byte(p.TempC), pattern, agitation,
			byte(-p.PauseS), 0, rpm, byte(math.Round(p.FlowRate*10)))
	}
	// Bypass water is one more segment, with no flow. The ratio leaves it out.
	if b := r.Bypass; b != (recipe.Bypass{}) {
		segments = append(segments, byte(b.VolumeML), byte(b.TempC), 0, 0, 0, 0, 0, 0)
	}
	grind := byte(r.Grind)
	if r.Grind == 0 {
		grind = noGrind
	}
	// The machine loads a recipe only if this matches the water and dose.
	// What it expects at an exact half is unknown. We round to even, as the
	// one implementation reported working on hardware does.
	ratio := byte(math.RoundToEven(float64(total*10) / r.DoseG))

	data := append([]byte{byte(len(segments))}, segments...)
	return append(data, grind, ratio)
}

func patternBytes(p recipe.Pour) (pattern, agitation byte) {
	switch p.Pattern {
	case recipe.Spiral:
		if p.AgitateBefore {
			agitation |= 1
		}
		if p.Agitate {
			agitation |= 2
		}
		return 2, agitation
	case recipe.Ring:
		return 1, 0
	default: // center
		return 0, 0
	}
}
