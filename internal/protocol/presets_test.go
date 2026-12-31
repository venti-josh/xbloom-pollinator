package protocol

import (
	"bytes"
	"encoding/hex"
	"slices"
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

// A slot with another cup than the Omni dripper, as the owner's xBloom app wrote
// it. Its second pour has a flow of 0, which our limits refuse, so only the head
// of the frame, up to the flags, is compared.
func TestPresetFlagsSayTheCup(t *testing.T) {
	captured, err := hex.DecodeString("580102f62c21000000" + "0102151037550200fb0078230555000000000000fe32" + "97f4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(captured); err != nil {
		t.Fatal(err)
	}
	other := example()
	other.DoseG, other.Grind, other.Cup = 12, 0, recipe.OtherCup
	other.Pours = []recipe.Pour{
		{VolumeML: 55, TempC: 85, Pattern: recipe.Spiral, FlowRate: 3.5},
		{VolumeML: 5, TempC: 85, Pattern: recipe.Spiral, FlowRate: 3.5},
	}
	named := example()
	named.Cup = recipe.Omni
	frames, err := SavePresets(example(), named, other)
	if err != nil {
		t.Fatal(err)
	}
	const head = 12 // header and length, 01, slot and flags
	if got := frames[2]; !bytes.Equal(got[:head], captured[:head]) {
		t.Errorf("head = % x, want % x", got[:head], captured[:head])
	}
	for i, flags := range []byte{0x12, 0x12, 0x15} {
		if got := frames[i][head-1]; got != flags {
			t.Errorf("frame %d: flags %#02x, want %#02x", i, got, flags)
		}
	}
	// The scale is the other half of the byte.
	if got := presetFrame(2, false, other)[head-1]; got != 0x05 {
		t.Errorf("flags without the scale = %#02x, want 0x05", got)
	}
}

// What is loaded to be brewed holds no cup type that we know.
func TestLoadFramesDoNotSayTheCup(t *testing.T) {
	other := example()
	other.Cup = recipe.OtherCup
	want, _ := LoadFrames(example())
	got, err := LoadFrames(other)
	if err != nil || !slices.Equal(hexes(got), hexes(want)) {
		t.Errorf("frames = %v, %v", hexes(got), err)
	}
}
