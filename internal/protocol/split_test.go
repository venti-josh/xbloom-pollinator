package protocol

import (
	"encoding/hex"
	"math/rand/v2"
	"slices"
	"testing"
)

func TestSplit(t *testing.T) {
	const (
		armed = "580207571f10000000c11f000000ce5e"
		ack   = "580207411f0c000000c1ab6a"
	)
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"one frame", armed, []string{armed}},
		{"two joined", armed + ack, []string{armed, ack}},
		{"three joined", ack + armed + ack, []string{ack, armed, ack}},
		{"trailing junk", armed + "0102", []string{armed, "0102"}},
		{"truncated second frame", armed + ack[:20], []string{armed, ack[:20]}},
		{"not a frame", "ffffffffffffffffffffffff", []string{"ffffffffffffffffffffffff"}},
		{"junk before a frame is not resynchronised", "00" + armed, []string{"00" + armed}},
		{"zero length field", "580207571f00000000c11f000000ce5e", []string{"580207571f00000000c11f000000ce5e"}},
		{"length below any frame", "580207571f01000000c11f000000ce5e", []string{"580207571f01000000c11f000000ce5e"}},
		{"huge length field", "580207571fffffffffc11f000000ce5e", []string{"580207571fffffffffc11f000000ce5e"}},
		{"bad checksum still splits by length", armed[:30] + "00" + ack, []string{armed[:30] + "00", ack}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, part := range Split(unhex(t, c.in)) {
				got = append(got, hex.EncodeToString(part))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Split(%s) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// Whatever arrives, Split returns and loses no bytes.
func TestSplitArbitraryInput(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		b := make([]byte, r.IntN(64))
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		if len(b) > 9 && r.IntN(2) == 0 {
			b[0], b[5], b[6], b[7], b[8] = 0x58, byte(r.IntN(20)), 0, 0, 0
		}
		if got := slices.Concat(Split(b)...); !slices.Equal(got, b) {
			t.Fatalf("Split(%x) lost bytes: %x", b, got)
		}
	}
}
