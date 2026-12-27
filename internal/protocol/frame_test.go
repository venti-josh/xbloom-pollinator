package protocol

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCRC(t *testing.T) {
	// The CRC-16/KERMIT check value given in docs/protocol.md.
	if got := crc16([]byte("123456789")); got != 0x2189 {
		t.Fatalf("crc16 = %#04x, want 0x2189", got)
	}
}

// Example frames from docs/protocol.md. The pours of the example recipe are
// shared by the load and preset-write frames.
const examplePours = "325c0202d300781e" + "465b0200fb00001e" + "415a0200fb00001e" + "375a0200fb00001e"

var goldenFrames = []struct {
	name    string
	typ     byte
	cmd     uint16
	payload string
	want    string
}{
	{"session start", 1, 0x1FA4, "01b900000001000000", "580101a41f1400000001b900000001000000bdd1"},
	{"status query", 1, 0x1F56, "01", "580101561f0c00000001c015"},
	{"load dose", 1, 0x1FA6, "010000000000000000" + "0f000000", "580101a61f180000000100000000000000000f00000050fd"},
	{"load cup", 1, 0x1FA8, "010000dc420000b442", "580101a81f14000000010000dc420000b44221a1"},
	{"load recipe", 1, 0x1F41, "0120" + examplePours + "3ca0",
		"580101411f2f0000000120325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca091da"},
	{"commit", 1, 0x1F42, "01", "580101421f0c000000017fcf"},
	{"start", 1, 0x9E46, "01", "580101469e0c0000000180a1"},
	{"cancel", 1, 0x9E47, "01", "580101479e0c00000001553e"},
	{"mode pro", 2, 0x2CF7, "0100000000", "580102f72c1000000001000000002a90"},
	{"mode auto", 2, 0x2CF7, "0191327856", "580102f72c100000000191327856ff58"},
	{"preset A", 2, 0x2CF6, "010012" + "20" + examplePours + "3ca0",
		"580102f62c3100000001001220325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca00838"},
	{"preset C", 2, 0x2CF6, "010202" + "20" + examplePours + "3ca0",
		"580102f62c3100000001020220325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca0fdd0"},
	{"notify armed", 7, 0x1F57, "c11f000000", "580207571f10000000c11f000000ce5e"},
	{"notify idle", 7, 0x1F57, "c101000000", "580207571f10000000c1010000002d33"},
	{"notify awaiting confirm", 7, 0x1F57, "c11e000000", "580207571f10000000c11e0000007542"},
	{"notify dose ack", 7, 0x1FA6, "c1", "580207a61f0c000000c12b8f"},
	{"notify recipe ack", 7, 0x1F41, "c1", "580207411f0c000000c1ab6a"},
	{"notify water", 7, 0x9E4B, "c100000000", "5802074b9e10000000c100000000fd32"},
	{"notify cup", 7, 0x5015, "c19eef4141", "580207155010000000c19eef4141ceba"},
	{"notify preset ack", 7, 0x2CF6, "c2", "580207f62c0c000000c2d204"},
}

func TestEncodeGolden(t *testing.T) {
	doc, err := os.ReadFile("../../docs/protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goldenFrames {
		t.Run(g.name, func(t *testing.T) {
			got := Encode(Frame{Type: g.typ, Cmd: g.cmd, Payload: unhex(t, g.payload)})
			if hex.EncodeToString(got) != g.want {
				t.Errorf("Encode = %x\nwant     %s", got, g.want)
			}
			if !strings.Contains(string(doc), g.want) {
				t.Errorf("frame %s is not in docs/protocol.md", g.want)
			}
		})
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	for _, g := range goldenFrames {
		t.Run(g.name, func(t *testing.T) {
			f, err := Decode(unhex(t, g.want))
			if err != nil {
				t.Fatal(err)
			}
			if f.Type != g.typ || f.Cmd != g.cmd || !bytes.Equal(f.Payload, unhex(t, g.payload)) {
				t.Errorf("Decode = {%#x %#04x %x}, want {%#x %#04x %s}", f.Type, f.Cmd, f.Payload, g.typ, g.cmd, g.payload)
			}
		})
	}
}

func TestDecodeCopiesPayload(t *testing.T) {
	// Bluetooth libraries may reuse the notification buffer.
	b := unhex(t, "580207571f10000000c11f000000ce5e")
	f, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	clear(b)
	if f.Payload[1] != 0x1F {
		t.Fatalf("payload changed with the input buffer: %x", f.Payload)
	}
}

func TestDecodeRejects(t *testing.T) {
	const good = "580207571f10000000c11f000000ce5e"
	cases := []struct {
		name string
		in   string
		want error
	}{
		{"empty", "", ErrShort},
		{"shorter than any frame", "580101421f0c00000001", ErrShort},
		{"truncated", good[:len(good)-2], ErrShort},
		{"flipped checksum byte", good[:len(good)-2] + "5f", ErrChecksum},
		{"changed payload", "580207571f10000000c101000000ce5e", ErrChecksum},
		{"wrong first byte", "59" + good[2:], ErrHeader},
		{"unknown type", "580209" + good[6:], ErrHeader},
		{"command from the machine side", "580201" + good[6:], ErrHeader},
		{"notification from the host side", "580107" + good[6:], ErrHeader},
		{"bytes after the declared length", good + "00", ErrHeader},
		{"declared length below the minimum", "580207571f05000000c11f000000ce5e", ErrHeader},
		{"declared length far beyond the data", "580207571fffffffffc11f000000ce5e", ErrShort},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Decode(unhex(t, c.in)); !errors.Is(err, c.want) {
				t.Errorf("Decode(%s) error = %v, want %v", c.in, err, c.want)
			}
		})
	}
}

func TestBuilders(t *testing.T) {
	if got := hex.EncodeToString(StatusQuery()); got != "580101561f0c00000001c015" {
		t.Errorf("StatusQuery = %s", got)
	}
	if got := hex.EncodeToString(SessionStart()); got != "580101a41f1400000001b900000001000000bdd1" {
		t.Errorf("SessionStart = %s", got)
	}
}

func TestUUIDs(t *testing.T) {
	doc, err := os.ReadFile("../../docs/protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{ServiceUUID, WriteCharUUID, NotifyCharUUID} {
		if !strings.Contains(string(doc), u) {
			t.Errorf("%s is not in docs/protocol.md", u)
		}
	}
}
