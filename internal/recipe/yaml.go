package recipe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Parse reads one recipe written as YAML. It does not judge the values: call
// Validate for that. It refuses what it would otherwise have to guess at: an
// unknown key, a key or list entry with no value, a value of the wrong kind, a
// number not written as a plain decimal, an empty file or more than one
// document. It also refuses a recipe without grind, where 0 is a choice (no
// grinding) that has to be written. Any other key left out reads as zero, which
// either is harmless (notes, ratio, agitate, pause, bypass) or Validate refuses.
func Parse(data []byte) (r Recipe, err error) {
	defer func() {
		// The YAML library has panicked on malformed input before.
		if p := recover(); p != nil {
			r, err = Recipe{}, fmt.Errorf("not a recipe file: %v", p)
		}
	}()

	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, second yaml.Node
	switch err := dec.Decode(&doc); {
	case errors.Is(err, io.EOF):
		return Recipe{}, errors.New("the recipe file is empty")
	case err != nil:
		return Recipe{}, plain(err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return Recipe{}, errors.New("not a recipe file: expected lines such as \"name: Morning cup\"")
	}
	switch err := dec.Decode(&second); {
	case err == nil:
		return Recipe{}, errors.New("a file must hold one recipe: remove what follows the first one")
	case !errors.Is(err, io.EOF):
		return Recipe{}, fmt.Errorf("there is something after the recipe that cannot be read: %w", plain(err))
	}

	if err := checkValues(&doc); err != nil {
		return Recipe{}, err
	}

	// Unknown keys are refused only when decoding from text, so read it again.
	dec = yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return Recipe{}, plain(err)
	}
	r.Cup = CupType(r.Cup)
	// A map, unlike the file's own lines, includes what "<<" merges in.
	var keys map[string]any
	if err := doc.Decode(&keys); err != nil {
		return Recipe{}, plain(err)
	}
	if _, ok := keys["grind"]; !ok {
		return Recipe{}, errors.New("grind is missing: " + writeGrind)
	}
	return r, nil
}

const writeGrind = `write the grind size, or "grind: 0" for coffee that is already ground`

// A plain decimal. The YAML library also reads 050 as octal 40, and takes 0x3c
// and 4_5.
var decimal = regexp.MustCompile(`^([-+]?((0|[1-9][0-9]*)(\.[0-9]*)?|\.[0-9]+)([eE][-+]?[0-9]+)?|[-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN))$`)

// checkValues refuses what the YAML library would read as something else
// without saying: no value (read as zero, or the list entry dropped), a number
// in another form, and a fraction where a whole number is wanted (cut short).
func checkValues(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := checkValue(n.Content[i], n.Content[i+1]); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if resolved(item).ShortTag() == "!!null" {
				return fmt.Errorf("line %d: an empty entry in the list (a bare \"-\"): remove it or fill it in", item.Line)
			}
		}
	}
	for _, c := range n.Content {
		if err := checkValues(c); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(key, value *yaml.Node) error {
	v := resolved(value)
	if v.ShortTag() == "!!null" {
		how := "give it one or remove the line"
		if key.Value == "grind" {
			how = writeGrind
		}
		return fmt.Errorf("line %d: %s has no value: %s", key.Line, key.Value, how)
	}
	whole := false
	switch key.Value {
	case "grind", "rpm", "volume", "temp", "pause":
		whole = true
	case "dose", "ratio", "flow":
	default:
		return nil // text, or a key that is refused later
	}
	if tag := v.ShortTag(); v.Kind != yaml.ScalarNode || tag != "!!int" && tag != "!!float" {
		return nil // not a number: decoding says so
	}
	if !decimal.MatchString(v.Value) {
		return fmt.Errorf("line %d: %s: write %q as a plain number, without leading zeros or underscores", value.Line, key.Value, v.Value)
	}
	var f float64
	if whole && v.Decode(&f) == nil && f != math.Trunc(f) {
		return fmt.Errorf("line %d: \"%g\" is not a whole number", value.Line, f)
	}
	return nil
}

// resolved follows an alias to what it names.
func resolved(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

var (
	unknownKey = regexp.MustCompile(`field (.*) not found in type \S+`)
	wrongType  = regexp.MustCompile("(?s)cannot unmarshal !!\\w+(?: `(.*)`)? into (\\S+)")
)

// plain rewords the YAML library's messages, which name Go types.
func plain(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	messages := make([]string, len(typeErr.Errors))
	for i, m := range typeErr.Errors {
		m = unknownKey.ReplaceAllString(m, `unknown key "$1"`)
		if found := wrongType.FindStringSubmatch(m); found != nil {
			value := "a list or group"
			if found[1] != "" {
				value = fmt.Sprintf("%q", found[1])
			}
			m = wrongType.ReplaceAllLiteralString(m, value+" is not "+kind(found[2]))
		}
		messages[i] = m
	}
	return errors.New(strings.Join(messages, "; "))
}

func kind(goType string) string {
	switch {
	case goType == "int":
		return "a whole number"
	case goType == "float64":
		return "a number"
	case goType == "bool":
		return "true or false"
	case goType == "string":
		return "text"
	case strings.HasPrefix(goType, "[]"):
		return "a list of pours"
	case strings.HasSuffix(goType, "Bypass"):
		return "a volume and a temp"
	}
	return "a pour"
}

// YAML returns r as it is saved in a file. ID is the file's name, so it is left
// out.
func (r Recipe) YAML() []byte {
	// The library loses characters from some strings when it chooses their
	// style itself, so lay the file out first and put the text in afterwards.
	const stand = "x"
	layout := r
	layout.Name = stand
	if r.Notes != "" {
		layout.Notes = stand
	}
	cup := CupType(r.Cup)
	if layout.Cup = cup; cup != "" {
		layout.Cup = stand
	}
	layout.Pours = slices.Clone(r.Pours)
	for i := range layout.Pours {
		layout.Pours[i].Pattern = stand
	}

	var doc yaml.Node
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	// Writing strings, numbers and booleans to a buffer cannot fail.
	must(doc.Encode(layout))
	setText(value(&doc, "name"), r.Name)
	if r.Notes != "" {
		setText(value(&doc, "notes"), r.Notes)
	}
	if cup != "" {
		setText(value(&doc, "cup"), cup)
	}
	if len(r.Pours) > 0 {
		for i, pour := range value(&doc, "pours").Content {
			setText(value(pour, "pattern"), r.Pours[i].Pattern)
		}
	}
	must(enc.Encode(&doc))
	must(enc.Close())
	return b.Bytes()
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// value returns the value of key in a mapping that has it. Content holds keys
// and values in turn, and a value may read like a key.
func value(mapping *yaml.Node, key string) *yaml.Node {
	i := 0
	for mapping.Content[i].Value != key {
		i += 2
	}
	return mapping.Content[i+1]
}

func setText(n *yaml.Node, s string) {
	n.Style = 0
	n.SetString(s) // a block for several lines
	// A block that starts with white space, or holds a line break other than
	// "\n", does not read back as written.
	if strings.TrimLeftFunc(s, unicode.IsSpace) != s || strings.ContainsAny(s, "\r\u0085\u2028\u2029") {
		n.Style = yaml.DoubleQuotedStyle
	}
}
