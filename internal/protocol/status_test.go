package protocol

import (
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

func notify(cmd uint16, payload ...byte) []byte {
	return Encode(Frame{Type: TypeNotify, Cmd: cmd, Payload: payload})
}

func weight(cmd uint16, v float32) []byte {
	return notify(cmd, binary.LittleEndian.AppendUint32([]byte{0xC1}, math.Float32bits(v))...)
}

func TestParseNotificationStates(t *testing.T) {
	// docs/protocol.md, "Machine states".
	states := map[byte]State{
		0x01: Idle, 0x0A: Resting, 0x0C: Error, 0x0F: Error, 0x10: Brewing, 0x1D: Loading, 0x1E: AwaitingConfirm,
		0x1F: Armed, 0x22: Brewing, 0x23: Brewing, 0x24: Done, 0x25: PresetsSaved, 0x3B: Brewing,
		0x41: AutoSelector, 0x43: SavingPresets,
	}
	for code := range 256 {
		raw := byte(code)
		e, ok := ParseNotification(notify(0x1F57, 0xC1, raw, 0, 0, 0))
		want := Event{Kind: KindState, Cmd: 0x1F57, HasState: true, State: states[raw], Raw: raw}
		if raw == 0x0C || raw == 0x0F {
			want.ErrorCode = code
		}
		if !ok || e != want {
			t.Errorf("state %#02x = %+v, %v, want %+v", raw, e, ok, want)
		}
	}
}

// The example frames of docs/protocol.md, "Notifications".
func TestParseNotificationCaptured(t *testing.T) {
	cases := []struct {
		golden string
		want   Event
	}{
		{"notify armed", Event{Kind: KindState, Cmd: 0x1F57, HasState: true, State: Armed, Raw: 0x1F}},
		{"notify idle", Event{Kind: KindState, Cmd: 0x1F57, HasState: true, State: Idle, Raw: 0x01}},
		{"notify awaiting confirm", Event{Kind: KindState, Cmd: 0x1F57, HasState: true, State: AwaitingConfirm, Raw: 0x1E}},
		{"notify dose ack", Event{Kind: KindAck, Cmd: 0x1FA6}},
		{"notify recipe ack", Event{Kind: KindAck, Cmd: 0x1F41}},
		{"notify preset ack", Event{Kind: KindAck, Cmd: 0x2CF6}},
		{"notify water", Event{Kind: KindWaterWeight, Cmd: 0x9E4B}},
	}
	for _, c := range cases {
		if e, ok := ParseNotification(unhex(t, golden(t, c.golden))); !ok || e != c.want {
			t.Errorf("%s = %+v, %v, want %+v", c.golden, e, ok, c.want)
		}
	}
	e, ok := ParseNotification(unhex(t, golden(t, "notify cup")))
	if !ok || e.Kind != KindCupWeight || math.Abs(e.CoffeeG-12.12) > 0.005 || e.WaterG != 0 || e.State != Unknown {
		t.Errorf("cup weight = %+v, %v", e, ok)
	}
}

func TestParseNotificationWeights(t *testing.T) {
	// Water is in milligrams on the wire.
	if e, ok := ParseNotification(weight(0x9E4B, 52500)); !ok || e.Kind != KindWaterWeight || e.WaterG != 52.5 {
		t.Errorf("water = %+v, %v", e, ok)
	}
	if e, ok := ParseNotification(weight(0x5015, 2000)); !ok || e.CoffeeG != 2000 {
		t.Errorf("cup = %+v, %v", e, ok)
	}
	nan, inf := float32(math.NaN()), float32(math.Inf(1))
	for name, b := range map[string][]byte{
		"cup NaN": weight(0x5015, nan), "cup Inf": weight(0x5015, inf), "cup -Inf": weight(0x5015, -inf),
		"cup negative": weight(0x5015, -0.5), "cup over": weight(0x5015, 2001),
		"water NaN": weight(0x9E4B, nan), "water negative": weight(0x9E4B, -1), "water over": weight(0x9E4B, 2_001_000),
	} {
		if e, ok := ParseNotification(b); ok {
			t.Errorf("%s was not dropped: %+v", name, e)
		}
	}
}

// Frames measured on firmware V12.0D.500. They carry no state code.
func TestParseNotificationSleep(t *testing.T) {
	for h, want := range map[string]Event{
		"580207491f0c000000c147b4": {Kind: KindState, Cmd: 0x1F49, HasState: true, State: Asleep},
		"5802074b1f0c000000c1fc83": {Kind: KindState, Cmd: 0x1F4B, HasState: true, State: Resting},
	} {
		if e, ok := ParseNotification(unhex(t, h)); !ok || e != want {
			t.Errorf("%s = %+v, %v, want %+v", h, e, ok, want)
		}
	}
	for _, cmd := range []uint16{0x1F49, 0x1F4B} {
		for _, payload := range [][]byte{{}, {0xC1, 1}, {0xC2}} {
			if e, ok := ParseNotification(notify(cmd, payload...)); !ok || e != (Event{Cmd: cmd}) {
				t.Errorf("%#04x with % x = %+v, %v", cmd, payload, e, ok)
			}
		}
	}
}

func info(serial, firmware string) []byte {
	data := make([]byte, 37)
	copy(data[0:13], serial)
	copy(data[13:19], "MODEL1")
	copy(data[19:29], firmware)
	data[33] = 1
	return data
}

func TestParseNotificationMachineInfo(t *testing.T) {
	const serial = "FAKESERIAL123" // made up
	e, ok := ParseNotification(notify(0x9E49, append([]byte{0xC1}, info(serial, "V12.0D.500")...)...))
	want := Event{Kind: KindMachineInfo, Cmd: 0x9E49, Firmware: "V12.0D.500"}
	if !ok || e != want {
		t.Errorf("info = %+v, %v, want %+v", e, ok, want)
	}
	// If the layout turns out to be wrong, what lands in the firmware field
	// must not be passed on.
	for _, odd := range []string{"", "FAKESERIAL", "IAL123MODE", "V12.0D.500"[1:], "\x00\x00V1.0"} {
		e, ok := ParseNotification(notify(0x9E49, append([]byte{0xC1}, info(serial, odd)...)...))
		if !ok || e.Kind != KindMachineInfo || e.Firmware != "" {
			t.Errorf("firmware %q = %+v, %v", odd, e, ok)
		}
	}
	// A short frame gives no firmware and nothing else of its content.
	e, ok = ParseNotification(notify(0x9E49, append([]byte{0xC1}, serial...)...))
	if !ok || e != (Event{Kind: KindMachineInfo, Cmd: 0x9E49}) {
		t.Errorf("short info = %+v, %v", e, ok)
	}
}

func TestParseNotificationOther(t *testing.T) {
	for name, b := range map[string][]byte{
		"unlisted code":          notify(0x9C40, 0xC1, 1, 2),
		"out of water response":  notify(0x9E4A, 0xC1),
		"state without a marker": notify(0x1F57, 0x1F, 0, 0, 0),
		"state without a state":  notify(0x1F57, 0xC1),
		"weight too short":       notify(0x5015, 0xC1, 1, 2),
		"empty payload":          notify(0x1F41),
		"ack without a marker":   notify(0x1F41, 7),
		"information, no marker": notify(0x9E49, info("FAKESERIAL123", "V12.0D.500")...),
	} {
		e, ok := ParseNotification(b)
		if !ok || e.Kind != KindOther || e != (Event{Cmd: e.Cmd}) {
			t.Errorf("%s = %+v, %v", name, e, ok)
		}
	}
	for _, cmd := range []uint16{0x1FA4, 0x1F56, 0x1FA8, 0x1F44, 0x1F42, 0x9E46, 0x9E47, 0x2CF6} {
		if e, ok := ParseNotification(notify(cmd, 0xC1)); !ok || e != (Event{Kind: KindAck, Cmd: cmd}) {
			t.Errorf("ack %#04x = %+v, %v", cmd, e, ok)
		}
	}
}

var hostileNotifications = []string{
	"",
	"58",
	"580207571f10000000c11f000000ce5f", // wrong checksum
	"580207571fffffffffc11f000000ce5e",
	"580207571f00000000c11f000000ce5e",
	"580101421f0c000000017fcf", // a command, not a notification
	"580207571f10000000c11f000000ce5e580207411f0c000000c1ab6a", // two frames
}

func TestParseNotificationRejects(t *testing.T) {
	for _, h := range hostileNotifications {
		if e, ok := ParseNotification(unhex(t, h)); ok || e != (Event{}) {
			t.Errorf("%s = %+v, %v", h, e, ok)
		}
	}
	if _, ok := ParseNotification(nil); ok {
		t.Error("nil accepted")
	}
}

func FuzzParseNotification(f *testing.F) {
	for _, h := range hostileNotifications {
		f.Add(unhex(f, h), uint16(0x1F57), []byte{0xC1})
	}
	f.Add([]byte{}, uint16(0x9E49), append([]byte{0xC1}, info("FAKESERIAL123", "FAKESERIAL")...))
	f.Fuzz(func(t *testing.T, raw []byte, cmd uint16, payload []byte) {
		ParseNotification(raw)
		// A well-formed frame reaches past the checksum test.
		e, ok := ParseNotification(notify(cmd, payload...))
		if ok && e.Kind != KindState && (e.State != Unknown || e.Raw != 0) {
			t.Errorf("%+v looks like a state report", e)
		}
		if strings.Contains(e.Firmware, "SERIAL") {
			t.Errorf("firmware = %q", e.Firmware)
		}
	})
}

// The layout firmware V12.0D.500 sends (docs/protocol.md, "Machine
// information"): 63 data bytes with 0xFF where the sources put a model.
func TestParseNotificationMeasuredMachineInfo(t *testing.T) {
	data := make([]byte, 63)
	copy(data, "A00B00C00D000") // made up
	copy(data[13:], "\xff\xff\xff\xff\xff\xff")
	copy(data[19:], "V12.0D.500")
	copy(data[29:], "\x11\x22\x33\x44\x55\x66\x77\x88") // made up
	copy(data[51:], "\x91\x32\x78\x56")                 // the Auto mode value
	e, ok := ParseNotification(notify(0x9E49, append([]byte{0xC1}, data...)...))
	if want := (Event{Kind: KindMachineInfo, Cmd: 0x9E49, Firmware: "V12.0D.500"}); !ok || e != want {
		t.Errorf("info = %+v, %v, want %+v", e, ok, want)
	}
}

// The last byte of the acknowledgement of StatusQuery; the first three are
// quoted from docs/captures and docs/protocol.md.
func TestParseNotificationStatusAck(t *testing.T) {
	ack := func(data ...byte) []byte { return notify(0x1F56, append([]byte{0xC1}, data...)...) }
	with := func(n int, last byte) []byte {
		b := make([]byte, n)
		b[n-1] = last
		return ack(b...)
	}
	plain := Event{Kind: KindAck, Cmd: 0x1F56}
	carrying := func(raw byte, s State, code int) Event {
		return Event{Kind: KindAck, Cmd: 0x1F56, HasState: true, State: s, Raw: raw, ErrorCode: code}
	}
	for _, c := range []struct {
		name  string
		frame []byte
		want  Event
	}{
		{"captured at rest", unhex(t, "580207561f1c000000c1000000000000000000000000001000410373"), carrying(0x41, AutoSelector, 0)},
		{"captured in 0x1D", unhex(t, "580207561f1c000000c10000000000000000000000000010001deaeb"), carrying(0x1D, Loading, 0)},
		{"captured armed", unhex(t, "580207561f1c000000c10000000000000000000000000010001ff8c8"), carrying(0x1F, Armed, 0)},
		{"resting", with(16, 0x0A), carrying(0x0A, Resting, 0)},
		{"refused", with(16, 0x0C), carrying(0x0C, Error, 0x0C)},
		{"unknown state", with(16, 0x77), carrying(0x77, Unknown, 0)},
		{"zero", with(16, 0), plain},
		{"no data", ack(), plain},
		{"15 bytes", with(15, 0x41), plain},
		{"17 bytes", with(17, 0x41), plain},
		{"another command", notify(0x1FA4, []byte{0: 0xC1, 16: 0x41}...), Event{Kind: KindAck, Cmd: 0x1FA4}},
	} {
		if e, ok := ParseNotification(c.frame); !ok || e != c.want {
			t.Errorf("%s = %+v, %v, want %+v", c.name, e, ok, c.want)
		}
	}
}

func TestShortData(t *testing.T) {
	notify := func(cmd uint16, payload ...byte) []byte {
		return Encode(Frame{Type: TypeNotify, Cmd: cmd, Payload: payload})
	}
	for name, c := range map[string]struct {
		frame []byte
		want  string
	}{
		"four bytes":          {notify(0x1FAC, 0xC1, 0x9C, 0x03, 0, 0), "9c030000"},
		"none":                {notify(0x1FAC, 0xC1), ""},
		"another marker":      {notify(0x1FAC, 0xC2, 1), "01"},
		"long":                {notify(0x1FAC, append([]byte{0xC1}, "NOT-A-SERIAL"...)...), ""},
		"machine information": {notify(cmdMachineInfo, 0xC1, 1, 2), ""},
		"the same low byte":   {notify(0x1149, 0xC1, 1, 2), ""},
		"no frame":            {[]byte("nonsense"), ""},
	} {
		if got := ShortData(c.frame); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
