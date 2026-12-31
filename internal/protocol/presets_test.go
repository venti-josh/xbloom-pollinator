package protocol

import (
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

// The write of a slot as the owner's xBloom app sent it and the machine took it:
// another cup than the Omni dripper, ground coffee, a single pour and bypass
// water, which the ratio of 5.0 does not count.
func TestPresetWithBypassGolden(t *testing.T) {
	const captured = "580102f62c21000000" + "0102151037550200fb0078230555000000000000fe32" + "97f4"
	r := recipe.Recipe{
		Name: "Captured", DoseG: 11, RPM: 120, Cup: recipe.OtherCup,
		Pours:  []recipe.Pour{{VolumeML: 55, TempC: 85, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3.5}},
		Bypass: recipe.Bypass{VolumeML: 5, TempC: 85},
	}
	frames, err := SavePresets(example(), example(), r)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(frames[2]); got != captured {
		t.Errorf("C = %s\nwant %s", got, captured)
	}
}

func TestPresetFlagsSayTheCup(t *testing.T) {
	other, named := example(), example()
	other.Cup, named.Cup = recipe.OtherCup, recipe.Omni
	frames, err := SavePresets(example(), named, other)
	if err != nil {
		t.Fatal(err)
	}
	const at = 11 // after the header, 01 and the slot
	for i, flags := range []byte{0x12, 0x12, 0x15} {
		if got := frames[i][at]; got != flags {
			t.Errorf("frame %d: flags %#02x, want %#02x", i, got, flags)
		}
	}
	// The scale is the other half of the byte.
	if got := presetFrame(2, false, other)[at]; got != 0x05 {
		t.Errorf("flags without the scale = %#02x, want 0x05", got)
	}
}

// The app wrote 1 for a pour whose recipe says to shake before it, and 0 to 3 in
// all.
func TestWhenToShake(t *testing.T) {
	for want, p := range map[string]recipe.Pour{
		"0200": {},
		"0201": {AgitateBefore: true},
		"0202": {Agitate: true},
		"0203": {Agitate: true, AgitateBefore: true},
	} {
		p.VolumeML, p.TempC, p.Pattern, p.FlowRate = 45, 91, recipe.Spiral, 3
		r := example()
		r.Pours[0] = p
		if got := hex.EncodeToString(recipeFrame(t, r).Payload[4:6]); got != want {
			t.Errorf("%+v = %s, want %s", p, got, want)
		}
	}
}

// Nobody has tried these on a machine, so no frame to load one is ever made.
func TestLoadRefusesWhatHasNotBeenTried(t *testing.T) {
	bypass, single := example(), example()
	bypass.Bypass = recipe.Bypass{VolumeML: 5, TempC: 85}
	single.Pours = single.Pours[:1]
	for _, r := range []recipe.Recipe{bypass, single} {
		if steps, err := LoadSteps(r); err == nil || steps != nil || err.Error() != r.NoBrew() {
			t.Errorf("LoadSteps = %v, %v", steps, err)
		}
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
