package recipe

import (
	"fmt"
	"math"
	"strings"
)

// FieldError is one thing wrong with a recipe.
type FieldError struct {
	Field   string // "dose", "pours", "pours[1].temp": the YAML keys
	Message string // for the person making coffee
}

// InvalidError is the refusal of a recipe the machine cannot take.
type InvalidError struct{ Problems []FieldError }

func (e *InvalidError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.Field + ": " + p.Message
	}
	return "invalid recipe: " + strings.Join(parts, " ")
}

const (
	minDose, maxDose     = 1, 18
	maxGrind             = 80
	minRPM, maxRPM       = 60, 120
	minVolume, maxVolume = 1, 4000
	minTemp, maxTemp     = 40, 95
	maxPause             = 255
	maxBypass            = 127 // one segment; more has not been seen on a dial
	maxRatioTenths       = 255 // the ratio is sent as one byte, in tenths

	// Flow limits in tenths of ml per second.
	minFlowTenths, maxFlowTenths = 30, 35

	// The machine takes the pours as segments whose total length is one byte.
	// A segment holds at most 127 ml: each pour needs 8 bytes, and 4 more for
	// every further 127 ml (docs/protocol.md, "Recipe payload").
	maxSegmentBytes = 255
	maxSegmentML    = 127
)

// Validate returns everything wrong with r, or nothing if the machine can take
// it.
func (r Recipe) Validate() []FieldError {
	var errs []FieldError
	add := func(field, message string, args ...any) {
		errs = append(errs, FieldError{field, fmt.Sprintf(message, args...)})
	}

	if strings.TrimSpace(r.Name) == "" {
		add("name", "Give the recipe a name.")
	}
	// NaN and infinity fail the first test or the second.
	doseOK := r.DoseG >= minDose && r.DoseG <= maxDose && r.DoseG == math.Trunc(r.DoseG)
	if !doseOK {
		add("dose", "Dose must be a whole number of grams from %d to %d.", minDose, maxDose)
	}
	if r.Grind < 0 || r.Grind > maxGrind {
		add("grind", "Grind must be from 1 to %d, or 0 for coffee that is already ground.", maxGrind)
	}

	allCenter := len(r.Pours) > 0
	for _, p := range r.Pours {
		allCenter = allCenter && p.Pattern == Center
	}
	switch {
	case r.RPM == 0 && allCenter:
	case r.RPM < minRPM || r.RPM > maxRPM || r.RPM%10 != 0:
		add("rpm", "RPM must be from %d to %d in steps of 10. It can be 0 only when every pour is center.", minRPM, maxRPM)
	}
	switch CupType(r.Cup) {
	case "", OtherCup:
	default:
		add("cup", "Cup must be omni or other.")
	}

	total, segmentBytes, volumesOK := 0, 0, true
	for i, p := range r.Pours {
		field := func(key string) string { return fmt.Sprintf("pours[%d].%s", i, key) }
		if p.VolumeML < minVolume || p.VolumeML > maxVolume {
			add(field("volume"), "Water must be from %d to %d ml.", minVolume, maxVolume)
			volumesOK = false
		} else {
			total += p.VolumeML
			segmentBytes += 8 + 4*((p.VolumeML-1)/maxSegmentML)
		}
		if p.TempC < minTemp || p.TempC > maxTemp {
			add(field("temp"), "Temperature must be from %d to %d °C.", minTemp, maxTemp)
		}
		switch p.Pattern {
		case Spiral:
		case Ring, Center:
			if p.Agitate || p.AgitateBefore {
				add(field("agitate"), "Agitate works only with the spiral pattern.")
			}
		default:
			add(field("pattern"), "Pattern must be spiral, ring or center.")
		}
		if p.PauseS < 0 || p.PauseS > maxPause {
			add(field("pause"), "Pause must be from 0 to %d seconds.", maxPause)
		}
		tenths := math.Round(p.FlowRate * 10)
		if !(tenths >= minFlowTenths && tenths <= maxFlowTenths && math.Abs(p.FlowRate*10-tenths) < 1e-9) {
			add(field("flow"), "Flow must be from 3.0 to 3.5 ml per second, in steps of 0.1.")
		}
	}

	if len(r.Pours) == 0 {
		add("pours", "A recipe needs at least one pour.")
	}
	if b := r.Bypass; b != (Bypass{}) {
		segmentBytes += 8
		if b.VolumeML < minVolume || b.VolumeML > maxBypass {
			add("bypass.volume", "Bypass water must be from %d to %d ml.", minVolume, maxBypass)
		}
		if b.TempC < minTemp || b.TempC > maxTemp {
			add("bypass.temp", "The temperature of the bypass water must be from %d to %d °C.", minTemp, maxTemp)
		}
	}
	if segmentBytes > maxSegmentBytes {
		add("pours", "That is more pours than the machine can hold. Use fewer or smaller pours.")
	}

	ratioOK := r.Ratio >= 0 && !math.IsInf(r.Ratio, 1) // false for NaN
	if !ratioOK {
		add("ratio", "Ratio must be a positive number, or left out.")
	}
	if !doseOK || !volumesOK || len(r.Pours) == 0 {
		return errs // there is no true ratio to compare with
	}
	ratio := float64(total) / r.DoseG
	mostML := maxRatioTenths * int(r.DoseG) / 10
	switch {
	case total*10 > maxRatioTenths*int(r.DoseG):
		add("ratio", "Too much water: %d ml. With %g g of coffee the most is %d ml.", total, r.DoseG, mostML)
	case ratioOK && r.Ratio != 0 && math.Abs(r.Ratio-ratio) > 0.05+1e-9:
		add("ratio", "The pours and dose make a ratio of 1:%.1f, not 1:%g. Change it or leave it out.", ratio, r.Ratio)
	}
	return errs
}
