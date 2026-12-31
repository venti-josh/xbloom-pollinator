package recipe

import (
	"bytes"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// example is the recipe of docs/protocol.md, "Example recipe".
func example() Recipe {
	return Recipe{
		Name: "Example", DoseG: 15, Grind: 60, RPM: 120,
		Pours: []Pour{
			{VolumeML: 50, TempC: 92, Pattern: Spiral, Agitate: true, PauseS: 45, FlowRate: 3.0},
			{VolumeML: 70, TempC: 91, Pattern: Spiral, PauseS: 5, FlowRate: 3.0},
			{VolumeML: 65, TempC: 90, Pattern: Spiral, PauseS: 5, FlowRate: 3.0},
			{VolumeML: 55, TempC: 90, Pattern: Spiral, PauseS: 5, FlowRate: 3.0},
		},
	}
}

func fields(errs []FieldError) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Field)
	}
	return out
}

// pours returns n equal spiral pours.
func pours(n, ml int) []Pour {
	p := make([]Pour, n)
	for i := range p {
		p[i] = Pour{VolumeML: ml, TempC: 90, Pattern: Spiral, FlowRate: 3.0}
	}
	return p
}

func TestValidate(t *testing.T) {
	allCenter := func(r *Recipe) {
		for i := range r.Pours {
			r.Pours[i].Pattern, r.Pours[i].Agitate = Center, false
		}
	}
	cases := []struct {
		name string
		edit func(*Recipe)
		want []string // fields, nil = valid
	}{
		{"example", func(*Recipe) {}, nil},
		{"no name", func(r *Recipe) { r.Name = "  " }, []string{"name"}},

		{"cup omni", func(r *Recipe) { r.Cup = Omni }, nil},
		{"other cup", func(r *Recipe) { r.Cup = OtherCup }, nil},
		{"unknown cup", func(r *Recipe) { r.Cup = "xpod" }, []string{"cup"}},

		{"dose 1", func(r *Recipe) { r.DoseG, r.Pours = 1, pours(2, 8) }, nil},
		{"dose 18", func(r *Recipe) { r.DoseG = 18 }, nil},
		{"dose 0", func(r *Recipe) { r.DoseG = 0 }, []string{"dose"}},
		{"dose 19", func(r *Recipe) { r.DoseG = 19 }, []string{"dose"}},
		{"dose fraction", func(r *Recipe) { r.DoseG = 15.5 }, []string{"dose"}},
		{"dose NaN", func(r *Recipe) { r.DoseG = math.NaN() }, []string{"dose"}},
		{"dose Inf", func(r *Recipe) { r.DoseG = math.Inf(1) }, []string{"dose"}},

		{"grind none", func(r *Recipe) { r.Grind = 0 }, nil},
		{"grind 1", func(r *Recipe) { r.Grind = 1 }, nil},
		{"grind 80", func(r *Recipe) { r.Grind = 80 }, nil},
		{"grind -1", func(r *Recipe) { r.Grind = -1 }, []string{"grind"}},
		{"grind 81", func(r *Recipe) { r.Grind = 81 }, []string{"grind"}},

		{"rpm 60", func(r *Recipe) { r.RPM = 60 }, nil},
		{"rpm 50", func(r *Recipe) { r.RPM = 50 }, []string{"rpm"}},
		{"rpm 130", func(r *Recipe) { r.RPM = 130 }, []string{"rpm"}},
		{"rpm between steps", func(r *Recipe) { r.RPM = 95 }, []string{"rpm"}},
		{"rpm 0 spiral", func(r *Recipe) { r.RPM = 0 }, []string{"rpm"}},
		{"rpm 0 all center", func(r *Recipe) { allCenter(r); r.RPM = 0 }, nil},
		{"rpm 0 only first center", func(r *Recipe) {
			r.RPM, r.Pours[0].Pattern, r.Pours[0].Agitate = 0, Center, false
		}, []string{"rpm"}},
		{"rpm 90 all center", func(r *Recipe) { allCenter(r); r.RPM = 90 }, nil},

		{"ratio right", func(r *Recipe) { r.Ratio = 16 }, nil},
		{"ratio rounded", func(r *Recipe) { r.DoseG, r.Ratio = 14, 17.1 }, nil}, // 240/14 = 17.14
		{"ratio disagrees", func(r *Recipe) { r.Ratio = 15.9 }, []string{"ratio"}},
		{"ratio negative", func(r *Recipe) { r.Ratio = -16 }, []string{"ratio"}},
		{"ratio NaN", func(r *Recipe) { r.Ratio = math.NaN() }, []string{"ratio"}},
		{"ratio Inf", func(r *Recipe) { r.Ratio = math.Inf(-1) }, []string{"ratio"}},
		{"ratio 25.5", func(r *Recipe) { r.DoseG, r.Pours = 10, []Pour{pours(1, 127)[0], pours(1, 128)[0]} }, nil},
		{"ratio above 25.5", func(r *Recipe) { r.DoseG, r.Pours = 10, []Pour{pours(1, 128)[0], pours(1, 128)[0]} }, []string{"ratio"}},

		{"one pour", func(r *Recipe) { r.Pours = r.Pours[:1] }, nil},
		{"two pours", func(r *Recipe) { r.Pours = r.Pours[:2] }, nil},
		{"no pours", func(r *Recipe) { r.Pours = nil }, []string{"pours"}},
		{"31 pours fill 248 bytes", func(r *Recipe) { r.DoseG, r.Pours = 18, pours(31, 10) }, nil},
		{"32 pours need 256 bytes", func(r *Recipe) { r.DoseG, r.Pours = 18, pours(32, 10) }, []string{"pours"}},
		{"31 pours and bypass need 256 bytes", func(r *Recipe) { r.DoseG, r.Pours, r.Bypass = 18, pours(31, 10), Bypass{5, 85} }, []string{"pours"}},

		{"bypass 1 ml", func(r *Recipe) { r.Bypass = Bypass{1, 40} }, nil},
		{"bypass 127 ml", func(r *Recipe) { r.Bypass = Bypass{127, 95} }, nil},
		{"bypass 128 ml", func(r *Recipe) { r.Bypass = Bypass{128, 85} }, []string{"bypass.volume"}},
		{"bypass without water", func(r *Recipe) { r.Bypass = Bypass{0, 85} }, []string{"bypass.volume"}},
		{"bypass without temperature", func(r *Recipe) { r.Bypass = Bypass{5, 0} }, []string{"bypass.temp"}},
		{"bypass too hot", func(r *Recipe) { r.Bypass = Bypass{5, 96} }, []string{"bypass.temp"}},
		{"the ratio does not count bypass", func(r *Recipe) { r.Ratio, r.Bypass = 16, Bypass{100, 85} }, nil},

		{"volume 1", func(r *Recipe) { r.Pours[1].VolumeML = 1 }, nil},
		{"volume 0", func(r *Recipe) { r.Pours[1].VolumeML = 0 }, []string{"pours[1].volume"}},
		{"volume 4001", func(r *Recipe) { r.Pours[1].VolumeML = 4001 }, []string{"pours[1].volume"}},
		{"volume 4000 is too much water", func(r *Recipe) { r.Pours[1].VolumeML = 4000 }, []string{"ratio"}},
		{"volume huge", func(r *Recipe) { r.Pours[0].VolumeML, r.Pours[1].VolumeML = math.MaxInt, math.MaxInt },
			[]string{"pours[0].volume", "pours[1].volume"}},

		{"temp 40", func(r *Recipe) { r.Pours[2].TempC = 40 }, nil},
		{"temp 95", func(r *Recipe) { r.Pours[2].TempC = 95 }, nil},
		{"temp 39", func(r *Recipe) { r.Pours[2].TempC = 39 }, []string{"pours[2].temp"}},
		{"temp 96", func(r *Recipe) { r.Pours[2].TempC = 96 }, []string{"pours[2].temp"}},

		{"ring", func(r *Recipe) { r.Pours[1].Pattern = Ring }, nil},
		{"unknown pattern", func(r *Recipe) { r.Pours[1].Pattern = "zigzag" }, []string{"pours[1].pattern"}},
		{"no pattern", func(r *Recipe) { r.Pours[1].Pattern = "" }, []string{"pours[1].pattern"}},
		{"agitate ring", func(r *Recipe) { r.Pours[0].Pattern = Ring }, []string{"pours[0].agitate"}},
		{"agitate before", func(r *Recipe) { r.Pours[1].AgitateBefore = true }, nil},
		{"agitate before a ring", func(r *Recipe) { r.Pours[1].Pattern, r.Pours[1].AgitateBefore = Ring, true }, []string{"pours[1].agitate"}},
		{"agitate center", func(r *Recipe) { r.Pours[0].Pattern = Center }, []string{"pours[0].agitate"}},

		{"pause 0", func(r *Recipe) { r.Pours[3].PauseS = 0 }, nil},
		{"pause 255", func(r *Recipe) { r.Pours[3].PauseS = 255 }, nil},
		{"pause -1", func(r *Recipe) { r.Pours[3].PauseS = -1 }, []string{"pours[3].pause"}},
		{"pause 256", func(r *Recipe) { r.Pours[3].PauseS = 256 }, []string{"pours[3].pause"}},

		{"flow 3.5", func(r *Recipe) { r.Pours[0].FlowRate = 3.5 }, nil},
		{"flow 3.3", func(r *Recipe) { r.Pours[0].FlowRate = 3.3 }, nil},
		{"flow 2.9", func(r *Recipe) { r.Pours[0].FlowRate = 2.9 }, []string{"pours[0].flow"}},
		{"flow 3.6", func(r *Recipe) { r.Pours[0].FlowRate = 3.6 }, []string{"pours[0].flow"}},
		{"flow between steps", func(r *Recipe) { r.Pours[0].FlowRate = 3.25 }, []string{"pours[0].flow"}},
		{"flow NaN", func(r *Recipe) { r.Pours[0].FlowRate = math.NaN() }, []string{"pours[0].flow"}},
		{"flow Inf", func(r *Recipe) { r.Pours[0].FlowRate = math.Inf(1) }, []string{"pours[0].flow"}},

		{"every problem at once", func(r *Recipe) {
			r.Name, r.DoseG, r.Grind, r.RPM = "", 0, 99, 1
			r.Pours[0].TempC, r.Pours[0].FlowRate, r.Pours[3].PauseS = 100, 0, 999
		}, []string{"name", "dose", "grind", "rpm", "pours[0].temp", "pours[0].flow", "pours[3].pause"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := example()
			c.edit(&r)
			errs := r.Validate()
			if got := fields(errs); !slices.Equal(got, c.want) {
				t.Errorf("fields = %v, want %v (%+v)", got, c.want, errs)
			}
			for _, e := range errs {
				if e.Message == "" {
					t.Errorf("%s has no message", e.Field)
				}
			}
		})
	}
}

const exampleYAML = `name: Example
dose: 15
grind: 60
rpm: 120
pours:
  - volume: 50
    temp: 92
    pattern: spiral
    agitate: true
    pause: 45
    flow: 3.0
  - {volume: 70, temp: 91, pattern: spiral, pause: 5, flow: 3}
  - {volume: 65, temp: 90, pattern: spiral, pause: 5, flow: 3}
  - {volume: 55, temp: 90, pattern: spiral, pause: 5, flow: 3}
`

func TestParse(t *testing.T) {
	got, err := Parse([]byte(exampleYAML))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, example()) {
		t.Errorf("Parse = %+v", got)
	}
}

// Parse does not judge values; Validate does.
func TestParseDoesNotValidate(t *testing.T) {
	r, err := Parse([]byte("dose: 500\ngrind: 0\n"))
	if err != nil || r.DoseG != 500 {
		t.Fatalf("Parse = %+v, %v", r, err)
	}
}

var hostile = []struct {
	name, in, inError string
}{
	{"empty", "", "empty"},
	{"only a comment", "# nothing\n", "empty"},
	{"only a document marker", "---\n", ""},
	{"null", "null\n", ""},
	{"a list", "- a\n- b\n", ""},
	{"a bare word", "coffee", ""},
	{"unknown key", "name: x\nstrength: 3\n", `"strength"`},
	{"unknown pour key", "pours:\n  - volme: 50\n", `"volme"`},
	{"id is not a key", "id: x\n", `"id"`},
	{"duplicate key", "dose: 15\ndose: 16\n", "dose"},
	{"two documents", "name: a\n---\nname: b\n", "one recipe"},
	{"second document broken", "name: a\n---\n{", "after the recipe"},
	{"a document after an end marker", "name: a\n...\nname: b\n", "after the recipe"},
	{"junk after the recipe", "{name: a, grind: 0} junk\n", "after the recipe"},
	{"bracket after the recipe", "name: a\n...\n]\n", "after the recipe"},
	{"no grind key", "name: a\ndose: 15\n", "grind: 0"},
	{"empty grind", "name: a\ngrind:\ndose: 15\n", "line 2: grind"},
	{"null grind", "grind: ~\n", "grind: 0"},
	{"grind null through an alias", "name: &n null\ngrind: *n\n", "line 1: name"},
	{"empty pause", "grind: 0\npours:\n  - volume: 50\n    pause:\n    flow: 3\n", "line 4: pause"},
	{"null dose", "grind: 0\ndose: null\n", "line 2: dose"},
	{"empty notes", "notes:\ngrind: 0\n", "line 1: notes"},
	{"empty pours", "grind: 0\npours:\n", "line 2: pours"},
	{"bare dash", "grind: 0\npours:\n  - volume: 50\n  -\n  - volume: 60\n", "line 4: an empty"},
	{"tilde entry", "grind: 0\npours:\n  - ~\n  - volume: 60\n", "line 3: an empty"},
	{"bare dash at the end", "grind: 0\npours:\n  - volume: 50\n  -\n", "line 4: an empty"},
	{"null in a flow list", "grind: 0\npours: [{volume: 50}, null]\n", "line 2: an empty"},
	{"leading zero", "grind: 0\npours:\n  - volume: 050\n", `line 3: volume: write "050"`},
	{"leading zero grind", "grind: 060\n", "060"},
	{"leading zero with nine", "grind: 09\n", "09"},
	{"negative leading zero", "grind: -010\n", "-010"},
	{"leading zero float", "grind: 0\ndose: 015.0\n", "015.0"},
	{"hex", "grind: 0x3c\n", "0x3c"},
	{"octal", "grind: 0\nrpm: 0o170\n", "0o170"},
	{"binary", "grind: 0\npours:\n  - temp: 0b1011100\n", "0b1011100"},
	{"underscore", "grind: 0\npours:\n  - pause: 4_5\n", "4_5"},
	{"underscore float", "grind: 0\nratio: 1_6.0\n", "1_6.0"},
	{"tagged octal", "grind: !!int \"050\"\n", "050"},
	{"octal through an alias", "name: &v 050\ngrind: *v\n", "050"},
	{"leading zero in a merge", "<<: {grind: 010}\n", "010"},
	{"wrong type for dose", "dose: heavy\n", "heavy"},
	{"fraction for temp", "pours:\n  - temp: 92.5\n", "92.5"},
	{"fraction for grind", "grind: 60.5\n", "60.5"},
	{"huge grind", "grind: 99999999999999999999\n", ""},
	{"pours not a list", "pours: many\n", ""},
	{"list for name", "name: [a]\n", ""},
	{"unclosed flow", "pours: [{volume: 1", ""},
	{"tab indent", "pours:\n\t- volume: 1\n", ""},
	{"alias to itself", "pours: &a [*a]\n", ""},
	{"unknown alias", "name: *nobody\n", ""},
	{"binary junk", "\x00\x01\x02\xff", ""},
	{"deep nesting", strings.Repeat("[", 100000), ""},
}

func TestParseRejectsMalformed(t *testing.T) {
	for _, c := range hostile {
		t.Run(c.name, func(t *testing.T) {
			r, err := Parse([]byte(c.in))
			if err == nil {
				t.Fatalf("accepted as %+v", r)
			}
			if !strings.Contains(err.Error(), c.inError) {
				t.Errorf("error %q does not mention %q", err, c.inError)
			}
			if strings.Contains(err.Error(), "recipe.") || strings.Contains(err.Error(), "!!") {
				t.Errorf("error %q is written for a programmer", err)
			}
		})
	}
}

// Only plain decimals are numbers, but every plain decimal is.
func TestParseNumbers(t *testing.T) {
	for in, want := range map[string]float64{"0": 0, "15": 15, "+15": 15, "-1": -1, "0.5": .5, "15.0": 15, ".5": .5, "1e1": 10, "1.5e+01": 15} {
		r, err := Parse([]byte("grind: 0\ndose: " + in + "\n"))
		if err != nil || r.DoseG != want {
			t.Errorf("dose %s = %v, %v", in, r.DoseG, err)
		}
	}
	// Text fields keep what was typed.
	r, err := Parse([]byte("grind: 0\nname: 050\nnotes: 0x1F\n"))
	if err != nil || r.Name != "050" || r.Notes != "0x1F" {
		t.Errorf("Parse = %+v, %v", r, err)
	}
}

// An absent key stands where zero is harmless or Validate refuses it.
func TestParseAbsentKeys(t *testing.T) {
	r, err := Parse([]byte("grind: 0\npours:\n  - {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"name", "dose", "rpm", "pours[0].volume", "pours[0].temp", "pours[0].pattern", "pours[0].flow"}
	if got := fields(r.Validate()); !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	if _, err := Parse([]byte("<<: {grind: 5}\n")); err != nil {
		t.Errorf("grind from a merge: %v", err)
	}
}

func TestTooMuchWaterMessage(t *testing.T) {
	r := example()
	r.DoseG, r.Pours = 10, pours(2, 128)
	errs := r.Validate()
	want := "Too much water: 256 ml. With 10 g of coffee the most is 255 ml."
	if len(errs) != 1 || errs[0].Message != want {
		t.Errorf("errors = %+v", errs)
	}
}

// Everything YAML writes reads back equal, whatever its values.
func TestYAMLRoundTripValues(t *testing.T) {
	ground := example()
	ground.Grind = 0
	odd := example()
	odd.Name, odd.DoseG, odd.Grind, odd.RPM, odd.Ratio = "", 1e21, -10, 0, 1e-7
	odd.Pours[0].FlowRate, odd.Pours[1].FlowRate = math.Inf(1), math.Inf(-1)
	for _, r := range []Recipe{ground, odd} {
		got, err := Parse(r.YAML())
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("came back as %+v (%v)\n%s", got, err, r.YAML())
		}
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	r := example()
	r.Ratio = 16
	for _, notes := range []string{"", "bright, floral", "two\nlines\n", "  leading space\nthen more",
		"\nstarts with a newline", "\ttab\nx", "crlf\r\nline", "yes", "123", "null", "a: b # c", "café ☕", "trailing space \n"} {
		r.Notes = notes
		got, err := Parse(r.YAML())
		if err != nil {
			t.Fatalf("notes %q: %v\n%s", notes, err, r.YAML())
		}
		if !reflect.DeepEqual(got, r) {
			t.Errorf("notes %q came back as %q\n%s", notes, got.Notes, r.YAML())
		}
	}
}

// A name or notes may be a word that is also a key of the file.
func TestYAMLRoundTripOfKeyWords(t *testing.T) {
	for _, word := range []string{"name", "notes", "pours", "pattern"} {
		r := example()
		for _, notes := range []string{word, "bright"} {
			r.Name, r.Notes = word, notes
			got, err := Parse(r.YAML())
			if err != nil || !reflect.DeepEqual(got, r) {
				t.Errorf("name %q, notes %q came back as %+v (%v)\n%s", word, notes, got, err, r.YAML())
			}
		}
	}
}

func TestYAMLKeys(t *testing.T) {
	r := example()
	r.ID, r.Notes, r.Ratio = "not-written", "sweet", 16
	y := string(r.YAML())
	for _, want := range []string{"name: Example\nnotes: sweet\ndose: 15\ngrind: 60\nratio: 16\nrpm: 120\npours:\n  - volume: 50\n    temp: 92\n    pattern: spiral\n    agitate: true\n    pause: 45\n    flow: 3\n"} {
		if !strings.HasPrefix(y, want) {
			t.Errorf("YAML =\n%s\nwant it to start\n%s", y, want)
		}
	}
	r.Notes, r.Ratio = "", 0
	if y := string(r.YAML()); strings.Contains(y, "notes") || strings.Contains(y, "ratio") || strings.Contains(y, "not-written") {
		t.Errorf("empty notes and ratio should be left out:\n%s", y)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(exampleYAML))
	for _, c := range hostile {
		if len(c.in) < 1000 {
			f.Add([]byte(c.in))
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Parse(b)
		if err != nil {
			return
		}
		r.Validate()
		again, err := Parse(r.YAML())
		if err != nil {
			t.Fatalf("cannot read back what was written for %q: %v\n%s", b, err, r.YAML())
		}
		if !bytes.Equal(again.YAML(), r.YAML()) {
			t.Errorf("%q changed:\n%s\nthen\n%s", b, r.YAML(), again.YAML())
		}
	})
}

// Whatever text a form or an agent puts in, the file gives it back.
func FuzzText(f *testing.F) {
	for _, s := range []string{"", "a", " a\nb", "a\n", "\n\n", "a\r", "- x: y", "|", "\u2028x\ny", "\u0085", "\ufeffa\nb", "\xff\n", "<<", "~", "1:30"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r := example()
		r.Name, r.Notes, r.Pours[0].Pattern = s, s, s
		got, err := Parse(r.YAML())
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("%q came back as %q, %q (%v)\n%s", s, got.Name, got.Notes, err, r.YAML())
		}
	})
}

// "" is the one way a recipe holds the Omni dripper, so that nothing ever tells
// it from "omni", and a file from before there was a choice stays as it is.
func TestCup(t *testing.T) {
	plain := example().YAML()
	if bytes.Contains(plain, []byte("cup")) {
		t.Errorf("an Omni recipe names its cup:\n%s", plain)
	}
	named := example()
	named.Cup = Omni
	if got := named.YAML(); !bytes.Equal(got, plain) {
		t.Errorf("written as:\n%s", got)
	}
	for written, want := range map[string]string{
		string(plain): "", string(plain) + "cup: omni\n": "", string(plain) + "cup: other\n": OtherCup,
	} {
		r, err := Parse([]byte(written))
		if err != nil || r.Cup != want || len(r.Validate()) != 0 {
			t.Errorf("cup = %q, want %q: %v\n%s", r.Cup, want, err, written)
		}
	}
	other := example()
	other.Cup = OtherCup
	if r, err := Parse(other.YAML()); err != nil || !reflect.DeepEqual(r, other) {
		t.Errorf("read back %+v, %v\n%s", r, err, other.YAML())
	}
	if _, err := Parse(append(plain, "cup:\n"...)); err == nil {
		t.Error("a cup with no value was taken")
	}
	other.Cup = "Paper"
	if p := other.Validate(); len(p) != 1 || p[0] != (FieldError{"cup", "Cup must be omni or other."}) {
		t.Errorf("problems = %+v", p)
	}
}

// What was added later is written only where it is used, so that a file from
// before stays byte for byte what it was.
func TestShakeBeforeAndBypassInYAML(t *testing.T) {
	if plain := string(example().YAML()); strings.Contains(plain, "before") || strings.Contains(plain, "bypass") {
		t.Errorf("an ordinary recipe has them:\n%s", plain)
	}
	r := example()
	r.Pours = r.Pours[:1]
	r.Pours[0].AgitateBefore, r.Bypass = true, Bypass{5, 85}
	text := string(r.YAML())
	for _, want := range []string{"    agitate_before: true\n", "bypass:\n  volume: 5\n  temp: 85\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if got, err := Parse([]byte(text)); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("read back as %+v, %v", got, err)
	}
	_, err := Parse([]byte("grind: 0\nbypass: 5\n"))
	if err == nil || !strings.Contains(err.Error(), "is not a volume and a temp") {
		t.Errorf("error = %v", err)
	}
	if _, err := Parse([]byte("grind: 0\nbypass: {volume: 5.5, temp: 85}\n")); err == nil {
		t.Error("a fraction was taken")
	}
}

func TestNoBrew(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Recipe)
		why  string
	}{
		"example":   {func(*Recipe) {}, ""},
		"two pours": {func(r *Recipe) { r.Pours = r.Pours[:2] }, ""},
		"before":    {func(r *Recipe) { r.Pours[0].AgitateBefore = true }, ""},
		"bypass":    {func(r *Recipe) { r.Bypass = Bypass{5, 85} }, "bypass water"},
		"one pour":  {func(r *Recipe) { r.Pours = r.Pours[:1] }, "single pour"},
	} {
		r := example()
		c.edit(&r)
		if got := r.NoBrew(); (got == "") != (c.why == "") || !strings.Contains(got, c.why) {
			t.Errorf("%s: %q", name, got)
		}
	}
}
