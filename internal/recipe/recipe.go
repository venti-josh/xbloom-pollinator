// Package recipe is the owner's recipe format: what a recipe holds, how it is
// written as YAML and which values the machine can take. The limits are those
// of docs/protocol.md, "Limits", taking the strictest range.
package recipe

// Pour patterns.
const (
	Spiral = "spiral"
	Ring   = "ring"
	Center = "center"
)

// Cup types, of which the machine's dials keep one. A Recipe holds the Omni
// dripper as "": CupType gives that form.
const (
	Omni     = "omni"
	OtherCup = "other"
)

// CupType returns a cup type in the one form a Recipe holds it, "" for Omni, so
// that two recipes never differ only in how they name it.
func CupType(cup string) string {
	if cup == Omni {
		return ""
	}
	return cup
}

// Pour is one pour of water. The YAML keys are the names the xBloom app uses.
type Pour struct {
	VolumeML int     `yaml:"volume"`
	TempC    int     `yaml:"temp"`
	Pattern  string  `yaml:"pattern"` // Spiral, Ring or Center
	Agitate  bool    `yaml:"agitate"` // spiral only
	PauseS   int     `yaml:"pause"`   // seconds to wait after the pour
	FlowRate float64 `yaml:"flow"`    // ml per second
}

// Recipe is one coffee recipe.
type Recipe struct {
	ID    string  `yaml:"-"` // the file name, assigned by the library
	Name  string  `yaml:"name"`
	Notes string  `yaml:"notes,omitempty"`
	DoseG float64 `yaml:"dose"`  // grams of coffee, whole
	Grind int     `yaml:"grind"` // 1 to 80; 0 is no grinding (ground coffee)
	// Ratio is water to coffee, 16 for 1:16. It is optional: 0 means work it
	// out from the pours and the dose, which is what is sent either way.
	Ratio float64 `yaml:"ratio,omitempty"`
	// RPM is the rotation speed. The machine takes one for the whole recipe,
	// carried on the first pour.
	RPM   int    `yaml:"rpm"`
	Cup   string `yaml:"cup,omitempty" json:",omitempty"` // "" (Omni) or OtherCup
	Pours []Pour `yaml:"pours"`
}
