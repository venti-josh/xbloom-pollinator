package probe

import (
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

// assertNoSerial fails if any part of the test serial can be read in s.
func assertNoSerial(t *testing.T, s string) {
	t.Helper()
	for i := 0; i+4 <= len(testSerial); i++ {
		part := testSerial[i : i+4]
		if strings.Contains(s, part) || strings.Contains(s, hex.EncodeToString([]byte(part))) {
			t.Fatalf("output shows %q of the serial:\n%s", part, s)
		}
	}
}

func render(r *redactor, packet []byte) string {
	var lines []string
	for _, f := range r.packet(packet) {
		lines = append(lines, f.hex+" "+f.desc)
	}
	return strings.Join(lines, "\n")
}

func TestRedactMachineInformation(t *testing.T) {
	got := render(&redactor{}, info())
	assertNoSerial(t, got)
	for _, want := range []string{"serial [redacted]", "V12.0D.500", `"J15"`, "580207499e", "c1" + strings.Repeat("xx", 13)} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	// The checksum is computed over the serial, so it is hidden too.
	if !strings.HasSuffix(strings.Fields(got)[0], "xxxx") {
		t.Errorf("checksum not hidden: %s", got)
	}
}

func TestRedactHidesAllDataWhenUnsure(t *testing.T) {
	badCRC := info()
	badCRC[len(badCRC)-1] ^= 0xFF
	shifted := slices.Concat([]byte{0, 0, 0}, infoData()[:34])
	wrongMarker := info()
	wrongMarker[9] = 0xC2
	otherType := info()
	otherType[1], otherType[2] = 0x01, 0x01
	cases := map[string][]byte{
		"bad checksum":            badCRC,
		"wrong marker":            wrongMarker,
		"longer than documented":  notify(0x9E49, append(infoData(), 1, 2, 3)...),
		"shorter than documented": notify(0x9E49, infoData()[:20]...),
		"shifted layout":          notify(0x9E49, shifted...),
		"low byte 49 elsewhere":   notify(0x1F49, infoData()...),
		"response header":         otherType,
		"truncated":               info()[:30],
		"second half of a split":  info()[15:],
		"inside a broken frame":   slices.Concat([]byte{0x58, 0x02, 0x07, 0x57, 0x1F, 0xFF, 0, 0, 0}, info()),
		"junk before":             slices.Concat([]byte{0}, info()),
	}
	for name, packet := range cases {
		t.Run(name, func(t *testing.T) {
			got := render(&redactor{}, packet)
			assertNoSerial(t, got)
			if !strings.Contains(got, "hidden") {
				t.Errorf("does not say that data is hidden:\n%s", got)
			}
		})
	}
}

func TestRedactJoinedPacket(t *testing.T) {
	got := render(&redactor{}, slices.Concat(state(0x01), info(), state(0x1F)))
	assertNoSerial(t, got)
	if n := len(strings.Split(got, "\n")); n != 3 {
		t.Errorf("%d lines, want 3:\n%s", n, got)
	}
	for _, want := range []string{"idle", "armed", "V12.0D.500"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestRedactSerialLearnedEarlierIsHiddenInOtherFrames(t *testing.T) {
	r := &redactor{}
	render(r, info())
	assertNoSerial(t, render(r, notify(0x1234, []byte(testSerial)...)))
	assertNoSerial(t, r.text("error from "+testSerial))
}

func TestRedactAddressBytes(t *testing.T) {
	r := &redactor{}
	r.address("AA:BB:CC:11:22:33")
	for _, data := range [][]byte{{0xAA, 0xBB, 0xCC, 0x11, 0x22, 0x33}, {0x33, 0x22, 0x11, 0xCC, 0xBB, 0xAA}} {
		if got := render(r, notify(0x1234, data...)); strings.Contains(got, hex.EncodeToString(data)) {
			t.Errorf("address bytes shown: %s", got)
		}
	}
}

func TestRedactText(t *testing.T) {
	r := &redactor{}
	for _, private := range []string{
		"AA:BB:CC:11:22:33",
		"/org/bluez/hci0/dev_AA_BB_CC_11_22_33/service000a",
		"no peer with address: 12345678-9abc-def0-1234-56789abcdef0",
	} {
		got := r.text(private)
		if strings.Contains(got, "CC:11") || strings.Contains(got, "CC_11") || strings.Contains(got, "56789abcdef0") {
			t.Errorf("text(%q) = %q", private, got)
		}
	}
	keep := "2026-12-26T10:11:12.345Z service 0000e0ff-3c17-d293-8e48-14fe2e4da212 char 0000ffe1-0000-1000-8000-00805f9b34fb"
	if got := r.text(keep); got != keep {
		t.Errorf("text changed %q into %q", keep, got)
	}
}

func TestShowPrivate(t *testing.T) {
	got := render(&redactor{off: true}, info())
	if !strings.Contains(got, testSerial) || !strings.Contains(got, hex.EncodeToString([]byte(testSerial))) {
		t.Errorf("with redaction off the serial should show:\n%s", got)
	}
}

func TestDescribe(t *testing.T) {
	r := &redactor{}
	for _, c := range []struct {
		packet []byte
		want   string
	}{
		{state(0x1F), "state 0x1F: armed"},
		{state(0x0C), "state 0x0C: refused: no water"},
		{state(0x99), "state 0x99: unknown"},
		{water(12500), "water weight 12.5 g"},
		{unhex(t, "580207155010000000c19eef4141ceba"), "cup weight 12.1 g"},
		{unhex(t, "580207411f0c000000c1ab6a"), "acknowledgement of 0x1F41"},
		{unhex(t, "580207f62c0c000000c2d204"), "preset slot received"},
		{notify(0x9C40, 1, 2), "code 0x9C40 (40000)"},
	} {
		if got := render(r, c.packet); !strings.Contains(got, c.want) {
			t.Errorf("render(%x) = %q, want %q", c.packet, got, c.want)
		}
	}
}
