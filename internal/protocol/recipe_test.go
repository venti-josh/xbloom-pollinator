package protocol

import (
	"bytes"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// example is the recipe of docs/protocol.md, "Example recipe".
func example() recipe.Recipe {
	return recipe.Recipe{
		Name: "Example", DoseG: 15, Grind: 60, RPM: 120,
		Pours: []recipe.Pour{
			{VolumeML: 50, TempC: 92, Pattern: recipe.Spiral, Agitate: true, PauseS: 45, FlowRate: 3.0},
			{VolumeML: 70, TempC: 91, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3.0},
			{VolumeML: 65, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3.0},
			{VolumeML: 55, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3.0},
		},
	}
}

func hexes(frames [][]byte) []string {
	var out []string
	for _, f := range frames {
		out = append(out, hex.EncodeToString(f))
	}
	return out
}

func golden(t *testing.T, name string) string {
	t.Helper()
	for _, g := range goldenFrames {
		if g.name == name {
			return g.want
		}
	}
	t.Fatalf("no golden frame %q", name)
	return ""
}

func TestLoadFramesGolden(t *testing.T) {
	frames, err := LoadFrames(example())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		golden(t, "session start"), golden(t, "status query"), golden(t, "load dose"),
		golden(t, "load cup"), golden(t, "load recipe"),
	}
	if got := hexes(frames); !slices.Equal(got, want) {
		t.Errorf("LoadFrames =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLoadSteps(t *testing.T) {
	steps, err := LoadSteps(example())
	if err != nil {
		t.Fatal(err)
	}
	frames, _ := LoadFrames(example())
	var waits []time.Duration
	for i, s := range steps {
		waits = append(waits, s.Wait)
		if !bytes.Equal(s.Frame, frames[i]) {
			t.Errorf("step %d differs from LoadFrames", i)
		}
	}
	// docs/protocol.md, "Loading a recipe". The last step waits for Armed.
	want := []time.Duration{500 * time.Millisecond, 2 * time.Second, 400 * time.Millisecond, 400 * time.Millisecond, 0}
	if !slices.Equal(waits, want) {
		t.Errorf("waits = %v, want %v", waits, want)
	}
}

// Loading never starts, commits or cancels a brew.
func TestLoadFramesNeverBrews(t *testing.T) {
	ground := example()
	ground.Grind = 0
	for _, r := range []recipe.Recipe{example(), ground} {
		frames, err := LoadFrames(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range frames {
			f, err := Decode(b)
			if err != nil {
				t.Fatal(err)
			}
			if f.Cmd == 0x1F42 || f.Cmd == 0x9E46 || f.Cmd == 0x9E47 {
				t.Errorf("load sequence holds %#04x", f.Cmd)
			}
		}
	}
}

func TestLoadFramesRefusesInvalid(t *testing.T) {
	r := example()
	r.Pours[1].TempC = 100
	r.DoseG = 15.5
	frames, err := LoadFrames(r)
	if err == nil || frames != nil {
		t.Fatalf("LoadFrames = %x, %v", frames, err)
	}
	for _, field := range []string{"dose", "pours[1].temp"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not name %s", err, field)
		}
	}
	if steps, err := LoadSteps(recipe.Recipe{}); err == nil || steps != nil {
		t.Errorf("LoadSteps of nothing = %v, %v", steps, err)
	}
}

func TestInvalidRecipeErrorCarriesFields(t *testing.T) {
	bad := example()
	bad.Pours[1].TempC = 100
	_, loadErr := LoadSteps(bad)
	_, saveErr := SavePresets(example(), bad, example())
	for _, err := range []error{loadErr, saveErr} {
		var invalid *recipe.InvalidError
		if !errors.As(err, &invalid) {
			t.Fatalf("%v carries no fields", err)
		}
		if len(invalid.Problems) != 1 || invalid.Problems[0].Field != "pours[1].temp" {
			t.Errorf("problems = %+v", invalid.Problems)
		}
	}
}

// recipeFrame returns the command and payload of the recipe frame of r.
func recipeFrame(t *testing.T, r recipe.Recipe) Frame {
	t.Helper()
	frames, err := LoadFrames(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Decode(frames[len(frames)-1])
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestNoGrind(t *testing.T) {
	r := example()
	r.Grind = 0
	f := recipeFrame(t, r)
	if f.Cmd != 0x1F44 {
		t.Errorf("command = %#04x, want 0x1F44", f.Cmd)
	}
	if grind := f.Payload[len(f.Payload)-2]; grind != 0xFE {
		t.Errorf("grind byte = %#02x, want 0xFE", grind)
	}
}

func TestPatternsPauseFlowRPM(t *testing.T) {
	r := example()
	r.RPM = 90
	r.Pours = []recipe.Pour{
		{VolumeML: 100, TempC: 40, Pattern: recipe.Ring, FlowRate: 3.5},
		{VolumeML: 140, TempC: 95, Pattern: recipe.Center, PauseS: 255, FlowRate: 3.3},
	}
	// The second pour is over 127 ml: a 4-byte segment, then the remainder.
	want := "01" + "14" +
		"6428010000005a23" +
		"7f5f0000" + "0d5f000001000021" +
		"3ca0"
	if got := hex.EncodeToString(recipeFrame(t, r).Payload); got != want {
		t.Errorf("payload = %s\nwant      %s", got, want)
	}
}

func TestSegmentsOver127(t *testing.T) {
	for ml, segments := range map[int]string{
		127: "7f5a02000000781e",
		128: "7f5a0200" + "015a02000000781e",
		254: "7f5a0200" + "7f5a02000000781e",
		255: "7f5a0200" + "7f5a0200" + "015a02000000781e",
	} {
		r := example()
		r.DoseG = 18
		r.Pours = []recipe.Pour{
			{VolumeML: ml, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3},
			{VolumeML: 10, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3},
		}
		p := recipeFrame(t, r).Payload
		got := hex.EncodeToString(p[2 : len(p)-2-8])
		if got != segments {
			t.Errorf("%d ml = %s, want %s", ml, got, segments)
		}
		if int(p[1]) != len(p)-4 {
			t.Errorf("%d ml: length byte %d, want %d", ml, p[1], len(p)-4)
		}
	}
}

// The largest recipe Validate accepts still fits the length byte.
func TestMostPours(t *testing.T) {
	r := example()
	r.DoseG = 18
	r.Pours = nil
	for range 31 {
		r.Pours = append(r.Pours, recipe.Pour{VolumeML: 10, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3})
	}
	if p := recipeFrame(t, r).Payload; p[1] != 248 || len(p) != 252 {
		t.Errorf("length byte %d, payload %d bytes", p[1], len(p))
	}
}

func TestRatioByte(t *testing.T) {
	cases := []struct {
		dose, ml int // ml is the total water
		want     byte
	}{
		{15, 240, 160},
		{14, 240, 171}, // 171.4
		{13, 240, 185}, // 184.6
		{4, 37, 92},    // 92.5: a half goes to the even number
		{4, 39, 98},    // 97.5
		{10, 255, 255},
	}
	for _, c := range cases {
		r := example()
		r.DoseG = float64(c.dose)
		r.Pours = []recipe.Pour{
			{VolumeML: c.ml / 2, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3},
			{VolumeML: c.ml - c.ml/2, TempC: 90, Pattern: recipe.Spiral, FlowRate: 3},
		}
		p := recipeFrame(t, r).Payload
		if got := p[len(p)-1]; got != c.want {
			t.Errorf("%d ml over %d g = %d, want %d", c.ml, c.dose, got, c.want)
		}
	}
}

// A stated ratio within rounding of the true one changes nothing sent.
func TestStatedRatioIsNotSent(t *testing.T) {
	r := example()
	r.DoseG, r.Ratio = 14, 17.1
	p := recipeFrame(t, r).Payload
	if got := p[len(p)-1]; got != 171 {
		t.Errorf("ratio byte = %d, want 171", got)
	}
}

func TestBrewCommands(t *testing.T) {
	for name, got := range map[string][]byte{"commit": Commit(), "start": Start(), "cancel": Cancel(),
		"mode pro": SetMode(false), "mode auto": SetMode(true)} {
		if h := hex.EncodeToString(got); h != golden(t, name) {
			t.Errorf("%s = %s, want %s", name, h, golden(t, name))
		}
	}
}
