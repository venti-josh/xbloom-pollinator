package protocol

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

func TestSavePresetsAlwaysThree(t *testing.T) {
	ground := example()
	ground.Grind = 0
	coarse := example()
	coarse.Grind = 70
	frames, err := SavePresets(example(), ground, coarse)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 {
		t.Fatalf("%d frames", len(frames))
	}
	if got := hex.EncodeToString(frames[0]); got != golden(t, "preset A") {
		t.Errorf("A = %s\nwant %s", got, golden(t, "preset A"))
	}
	for i, grind := range []byte{60, 0xFE, 70} {
		f, err := Decode(frames[i])
		if err != nil {
			t.Fatal(err)
		}
		if f.Type != TypeDial || f.Cmd != 0x2CF6 {
			t.Errorf("frame %d: type %d, command %#04x", i, f.Type, f.Cmd)
		}
		if f.Payload[0] != 1 || f.Payload[1] != byte(i) || f.Payload[2] != 0x12 {
			t.Errorf("frame %d starts %x", i, f.Payload[:3])
		}
		if got := f.Payload[len(f.Payload)-2]; got != grind {
			t.Errorf("frame %d: grind byte %#02x, want %#02x", i, got, grind)
		}
	}
}

// The captured slot C write has the scale off, which SavePresets never asks
// for; the frame itself must still match.
func TestPresetScaleOffGolden(t *testing.T) {
	if got := hex.EncodeToString(presetFrame(2, false, example())); got != golden(t, "preset C") {
		t.Errorf("C = %s\nwant %s", got, golden(t, "preset C"))
	}
}

func TestSavePresetsRefusesInvalid(t *testing.T) {
	bad := example()
	bad.Grind = 81
	for i, slot := range []string{"A", "B", "C"} {
		set := []recipe.Recipe{example(), example(), example()}
		set[i] = bad
		frames, err := SavePresets(set[0], set[1], set[2])
		if err == nil || frames != nil {
			t.Fatalf("slot %s: %x, %v", slot, frames, err)
		}
		if !strings.Contains(err.Error(), "preset "+slot) || !strings.Contains(err.Error(), "grind") {
			t.Errorf("error = %q", err)
		}
	}
}
