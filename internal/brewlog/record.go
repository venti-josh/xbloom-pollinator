// Package brewlog keeps a record of every brew: what was asked for, what the
// machine said while it brewed, and what the owner thought of it. It knows
// nothing about the link to the machine; package recorder fills it.
package brewlog

import (
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Version is that of the records' format. A change that an older program would
// misread needs a new one; a new field does not.
const Version = 1

// Outcome is how a brew ended.
type Outcome string

const (
	Running    Outcome = "running"
	Finished   Outcome = "finished"
	Cancelled  Outcome = "cancelled"     // through this program
	Failed     Outcome = "machine error" // see ErrorCode
	Incomplete Outcome = "incomplete"    // see Reason
)

// Who can have begun a brew, besides "agent:<name>". "" is not known.
const (
	Owner     = "owner"
	AtMachine = "machine"
)

// Record is one brew. Samples come last in the file, so that a list can do
// without them.
type Record struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	By      string    `json:"by,omitempty"`
	// Recipe is a copy of what was sent, in the recipe's own encoding, and
	// Revision that of the recipe's file then.
	Recipe   *recipe.Recipe `json:"recipe,omitempty"`
	Revision string         `json:"revision,omitempty"`
	// Dials is what this program had last written to them, for a brew begun at
	// the machine, which does not say which one it was.
	Dials     []Dial  `json:"dials,omitempty"`
	Outcome   Outcome `json:"outcome"`
	Reason    string  `json:"reason,omitempty"` // a sentence, for Incomplete
	ErrorCode int     `json:"errorCode,omitempty"`
	Partway   bool    `json:"partway,omitempty"` // it was running when it was first seen
	Imported  bool    `json:"imported,omitempty"`
	Derived   Derived `json:"derived"`
	Verdict   Verdict `json:"verdict"`
	Samples   Samples `json:"samples"`
}

// Dial is a recipe that was on one of the machine's dials.
type Dial struct {
	Dial   string        `json:"dial"` // A, B or C
	Recipe recipe.Recipe `json:"recipe"`
}

// Verdict is what somebody thought of the coffee. Rating is 1 to 5, or 0 for none.
type Verdict struct {
	Note   string `json:"note,omitempty"`
	Rating int    `json:"rating,omitempty"`
}

// Samples are what the machine said, with the time since Started.
type Samples struct {
	Water  []Reading `json:"water"`
	Cup    []Reading `json:"cup"`
	Events []Event   `json:"events"`
}

// Reading is a weight. In a file it is [milliseconds, grams].
type Reading struct {
	MS int64
	G  float64
}

func (r Reading) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]float64{float64(r.MS), math.Round(r.G*100) / 100})
}

func (r *Reading) UnmarshalJSON(data []byte) error {
	var pair []float64
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return errors.New("a reading is a time and a weight")
	}
	r.MS, r.G = int64(pair[0]), pair[1]
	return nil
}

// Event is anything else the machine said: State is its state, if Code is that
// of a state report, and Data the raw bytes of what is not understood.
type Event struct {
	MS    int64  `json:"ms"`
	Code  uint16 `json:"code"`
	State byte   `json:"state,omitempty"`
	Data  string `json:"data,omitempty"`
}

// Derived is worked out from the samples by Derive.
type Derived struct {
	Pours []Pour `json:"pours"`
	// FirstWaterMS is when the water began, if that was seen. Until then the
	// machine grinds and gets ready; it does not tell the two apart.
	FirstWaterMS *int64  `json:"firstWaterMs,omitempty"`
	WaterG       float64 `json:"waterG"`
	CupG         float64 `json:"cupG"`
	// MissedG is water that ran while nothing was heard from the machine, and that
	// is in no pour.
	MissedG float64 `json:"missedG,omitempty"`
}

// Pour is a stretch in which the water weight rose.
type Pour struct {
	StartMS int64   `json:"startMs"`
	EndMS   int64   `json:"endMs"`
	Grams   float64 `json:"grams"`
	Partial bool    `json:"partial,omitempty"` // only a part of it was seen
	// PauseMS is from its end to the next pour, or nil if that is not known.
	PauseMS *int64 `json:"pauseMs,omitempty"`
}
