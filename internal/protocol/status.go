package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math"
	"regexp"
	"slices"
)

// State is what the machine is doing.
type State int

const (
	Unknown         State = iota // a code this project does not know: see Raw
	Idle                         // also after a brew, once the cup is lifted
	AutoSelector                 // Auto mode's preset selector; also sent when a brew ends
	Armed                        // recipe loaded, waiting for approval
	Brewing                      // grinding or pouring
	Paused                       // no state code means this yet, so it is never reported
	Done                         // coffee ready, cup still on the scale
	Error                        // the machine refused: see ErrorCode
	Loading                      // receiving a recipe
	AwaitingConfirm              // committed, counting down until confirmed
	SavingPresets
	PresetsSaved
	Resting // left alone for a while, or just awake: it has to be asked what it is doing
	Asleep  // left alone for longer: the cup weight is frozen
)

// states are the codes of docs/protocol.md, "Machine states".
var states = map[byte]State{
	0x01: Idle,
	0x0A: Resting,
	0x0C: Error, // no water
	0x0F: Error, // no beans
	0x10: Brewing,
	0x1D: Loading,
	0x1E: AwaitingConfirm,
	0x1F: Armed,
	0x22: Brewing, // grinding, then silent for about 20 s
	0x23: Brewing,
	0x24: Done,
	0x25: PresetsSaved,
	0x3B: Brewing,
	0x41: AutoSelector,
	0x43: SavingPresets,
}

// Kind says what a notification reports, and so which fields of Event are set.
type Kind int

const (
	KindOther       Kind = iota // only Cmd
	KindState                   // HasState, State, Raw and, for Error, ErrorCode
	KindWaterWeight             // WaterG
	KindCupWeight               // CoffeeG
	KindMachineInfo             // Firmware
	KindAck                     // the command in Cmd was received; see HasState
)

// Event is one notification from the machine. It never carries the machine's
// serial number.
type Event struct {
	Kind Kind
	Cmd  uint16 // the notification's code
	// HasState says that State, Raw and ErrorCode are set. Besides a state
	// report, the acknowledgement of StatusQuery can carry a state, which is
	// less certain: look at Kind too when waiting for the machine to change.
	HasState  bool
	State     State
	Raw       byte // the state code; 0 if the notification has none, as for Asleep
	ErrorCode int
	WaterG    float64
	CoffeeG   float64
	Firmware  string
}

const (
	cmdState       uint16 = 0x1F57
	cmdWaterWeight uint16 = 0x9E4B
	cmdCupWeight   uint16 = 0x5015
	cmdMachineInfo uint16 = 0x9E49
	cmdAsleep      uint16 = 0x1F49 // these two are a marker and no data
	cmdAwake       uint16 = 0x1F4B

	marker       = 0xC1 // first byte of a notification's payload
	presetMarker = 0xC2

	statusAckLen = 16 // data bytes in the acknowledgement of StatusQuery

	maxWeightG = 2000 // an untared scale reads nonsense
)

// acknowledged are the commands this project writes.
var acknowledged = []uint16{
	cmdSessionStart, cmdStatusQuery, cmdDose, cmdCup, cmdRecipe, cmdRecipeNoGrind,
	cmdCommit, cmdStart, cmdCancel, cmdPreset,
}

// ParseNotification reads one frame from the machine; use Split first. It
// reports false for bytes that are not a notification frame, and for a weight
// that is not a number from 0 to 2000 g.
func ParseNotification(b []byte) (Event, bool) {
	f, err := Decode(b)
	if err != nil || f.Type != TypeNotify {
		return Event{}, false
	}
	e := Event{Cmd: f.Cmd}
	if len(f.Payload) == 0 || f.Payload[0] != marker && f.Payload[0] != presetMarker {
		return e, true
	}
	if slices.Contains(acknowledged, f.Cmd) {
		e.Kind = KindAck
		if data := f.Payload[1:]; f.Cmd == cmdStatusQuery && len(data) == statusAckLen {
			// That the last byte is the machine's state is our inference: it was
			// so for the three values seen, 0x41, 0x1D and 0x1F. No state is 0.
			if raw := data[statusAckLen-1]; raw != 0 {
				e.setState(raw)
			}
		}
		return e, true
	}
	if f.Payload[0] != marker {
		return e, true
	}

	data := f.Payload[1:]
	switch {
	case f.Cmd == cmdState && len(data) > 0:
		e.Kind = KindState
		e.setState(data[0])
	case f.Cmd == cmdAsleep && len(data) == 0:
		e.Kind, e.HasState, e.State = KindState, true, Asleep
	case f.Cmd == cmdAwake && len(data) == 0:
		e.Kind, e.HasState, e.State = KindState, true, Resting
	case (f.Cmd == cmdWaterWeight || f.Cmd == cmdCupWeight) && len(data) >= 4:
		g := float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))
		if f.Cmd == cmdWaterWeight {
			g /= 1000 // sent in milligrams
		}
		if !(g >= 0 && g <= maxWeightG) { // also drops NaN
			return Event{}, false
		}
		if f.Cmd == cmdWaterWeight {
			e.Kind, e.WaterG = KindWaterWeight, g
		} else {
			e.Kind, e.CoffeeG = KindCupWeight, g
		}
	case f.Cmd == cmdMachineInfo:
		e.Kind, e.Firmware = KindMachineInfo, firmware(data)
	}
	return e, true
}

// maxShort is shorter than the machine's serial number, which has 13 bytes.
const maxShort = 8

// ShortData returns the data of a notification in hex, for a record of what this
// project does not understand yet. It is "" for data that could hold the machine's
// serial number: that of the machine information, and any that is long.
func ShortData(b []byte) string {
	f, err := Decode(b)
	if err != nil || f.Type != TypeNotify || f.Cmd&0xFF == cmdMachineInfo&0xFF || len(f.Payload) < 2 || len(f.Payload) > 1+maxShort {
		return ""
	}
	return hex.EncodeToString(f.Payload[1:])
}

func (e *Event) setState(raw byte) {
	e.HasState, e.Raw, e.State = true, raw, states[raw]
	if e.State == Error {
		e.ErrorCode = int(raw)
	}
}

var version = regexp.MustCompile(`^V[0-9]{1,3}\.[0-9A-Z]{1,4}\.[0-9]{1,4}$`)

// firmware reads the version from the machine information. The bytes before it
// hold the serial number and are never read. The offset was confirmed on firmware
// V12.0D.500 only, so anything that does not look like a version is left out.
func firmware(data []byte) string {
	const from, to, minLen = 19, 29, 34
	if len(data) < minLen {
		return ""
	}
	v, _, _ := bytes.Cut(data[from:to], []byte{0})
	if !version.Match(v) {
		return ""
	}
	return string(v)
}
