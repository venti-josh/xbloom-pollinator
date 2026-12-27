package probe

import (
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// A made-up serial: a letter and two digits, repeated.
const madeUpSerial = "A00B00C00D000"

// madeUpTail is the 34 bytes from offset 29 of the data. All but the mode are
// made up: the real ones are not decoded and may identify the machine.
func madeUpTail() []byte {
	tail := make([]byte, 34)
	for i := range tail {
		tail[i] = byte(0xA1 + i)
	}
	copy(tail[22:], autoMode) // offsets 51 to 54
	return tail
}

var autoMode = []byte{0x91, 0x32, 0x78, 0x56}

// realInfoData is the data of the information frame firmware V12.0D.500
// sends: the serial, six 0xFF where the sources put
// a model, the firmware and 34 binary bytes.
func realInfoData(t *testing.T) []byte {
	t.Helper()
	d := slices.Concat([]byte(madeUpSerial), []byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, []byte("V12.0D.500"), madeUpTail())
	if len(d) != 63 {
		t.Fatalf("data is %d bytes", len(d))
	}
	return d
}

func assertHidesMadeUpSerial(t *testing.T, s string) {
	t.Helper()
	for i := 0; i+4 <= len(madeUpSerial); i++ {
		part := madeUpSerial[i : i+4]
		if strings.Contains(s, part) || strings.Contains(s, hex.EncodeToString([]byte(part))) {
			t.Fatalf("output shows %q of the serial:\n%s", part, s)
		}
	}
}

// assertHidesBytes fails if any two neighbouring bytes of hidden are in s.
func assertHidesBytes(t *testing.T, s string, hidden []byte) {
	t.Helper()
	for i := 0; i+2 <= len(hidden); i++ {
		if part := hex.EncodeToString(hidden[i : i+2]); strings.Contains(s, part) {
			t.Fatalf("output shows the masked bytes %s:\n%s", part, s)
		}
	}
}

func TestRedactTheMeasuredInformationFrame(t *testing.T) {
	r := &redactor{}
	got := render(r, notify(0x9E49, realInfoData(t)...))
	assertHidesMadeUpSerial(t, got)
	assertHidesBytes(t, got, madeUpTail()[:22])
	assertHidesBytes(t, got, madeUpTail()[26:])
	for _, want := range []string{
		"580207499e4b000000c1" + strings.Repeat("xx", 13) + "ffffffffffff" +
			hex.EncodeToString([]byte("V12.0D.500")) + strings.Repeat("xx", 22) +
			"91327856" + strings.Repeat("xx", 8) + "xxxx ",
		"serial [redacted]", `firmware "V12.0D.500"`, "not decoded and hidden",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	// The serial is learned.
	assertHidesMadeUpSerial(t, render(r, notify(0x2CF8, []byte(madeUpSerial)...)))
	assertHidesMadeUpSerial(t, r.text("about "+madeUpSerial))
}

func TestRedactShowsOnlyKnownModeValues(t *testing.T) {
	for name, c := range map[string]struct {
		value []byte
		want  string
	}{
		"Pro":   {[]byte{0, 0, 0, 0}, "00000000"},
		"other": {[]byte{0xD1, 0xD2, 0xD3, 0xD4}, "xxxxxxxx"},
	} {
		t.Run(name, func(t *testing.T) {
			d := realInfoData(t)
			copy(d[51:], c.value)
			got := render(&redactor{}, notify(0x9E49, d...))
			if want := strings.Repeat("xx", 22) + c.want + strings.Repeat("xx", 10) + " "; !strings.Contains(got, want) {
				t.Errorf("output lacks %q:\n%s", want, got)
			}
		})
	}
}

func TestRedactMasksWhatTheDocumentedLayoutDoesNotName(t *testing.T) {
	d := slices.Concat([]byte(madeUpSerial), []byte("J15\x00\x00\x00"), []byte("V12.0D.500"),
		[]byte{0xE1, 0xE2, 0xE3, 0xE4, 0x01, 0x02, 0xE5, 0x03})
	got := render(&redactor{}, notify(0x9E49, d...))
	want := hex.EncodeToString([]byte("V12.0D.500")) + "xxxxxxxx0102xx03xxxx "
	if !strings.Contains(got, want) {
		t.Errorf("output lacks %q:\n%s", want, got)
	}
	// --show-private shows all of it.
	got = render(&redactor{off: true}, notify(0x9E49, d...))
	if !strings.Contains(got, "e1e2e3e40102e503") {
		t.Errorf("not all shown:\n%s", got)
	}
}

func TestRedactStaysStrictAboutOtherShapes(t *testing.T) {
	change := func(f func([]byte) []byte) []byte { return notify(0x9E49, f(realInfoData(t))...) }
	for name, packet := range map[string][]byte{
		"a byte shorter":              change(func(d []byte) []byte { return d[:62] }),
		"a byte longer":               change(func(d []byte) []byte { return append(d, 0) }),
		"no 0xFF":                     change(func(d []byte) []byte { copy(d[13:], "J15\x00\x00\x00"); return d }),
		"one byte not FF":             change(func(d []byte) []byte { d[15] = 0; return d }),
		"no firmware":                 change(func(d []byte) []byte { copy(d[19:], "1234567890"); return d }),
		"serial not text":             change(func(d []byte) []byte { d[0] = 1; return d }),
		"documented length, FF model": change(func(d []byte) []byte { return d[:37] }),
	} {
		t.Run(name, func(t *testing.T) {
			got := render(&redactor{}, packet)
			assertHidesMadeUpSerial(t, got)
			if !strings.Contains(got, "data hidden") {
				t.Errorf("not hidden:\n%s", got)
			}
		})
	}
}

func TestTryReadShowsRepliesAfterTheMeasuredFrame(t *testing.T) {
	info := notify(0x9E49, realInfoData(t)...)
	reply := unhex(t, "580207f22c10000000c270030000a0f6") // docs/protocol.md
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		switch frame.Cmd {
		case 0x1F56:
			f.send(info, state(0x41))
		case tried:
			f.send(reply)
		}
	}}
	code, out := tryRead(t, f)
	assertHidesMadeUpSerial(t, out)
	if code != 0 || !strings.Contains(out, hex.EncodeToString(reply)) {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestCtrlCWarningSaysItSkipsTheDisconnect(t *testing.T) {
	if !strings.Contains(stillWatching(testPace.afterStop), "without disconnecting") {
		t.Errorf("warning = %q", stillWatching(testPace.afterStop))
	}
}
