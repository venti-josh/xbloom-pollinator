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
// Validate for that. An unknown key, a value of the wrong kind, an empty file
// or more than one document is an error.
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
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return Recipe{}, errors.New("a file must hold one recipe: remove the \"---\" and what follows it")
	}

	if err := checkWhole(&doc); err != nil {
		return Recipe{}, err
	}

	// Unknown keys are refused only when decoding from text, so read it again.
	dec = yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return Recipe{}, plain(err)
	}
	return r, nil
}

// checkWhole refuses a fraction where a whole number is wanted, which the YAML
// library would cut short without saying.
func checkWhole(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			switch n.Content[i].Value {
			case "grind", "rpm", "volume", "temp", "pause":
				v := n.Content[i+1]
				var f float64
				if v.Decode(&f) == nil && f != math.Trunc(f) {
					return fmt.Errorf("line %d: \"%g\" is not a whole number", v.Line, f)
				}
			}
		}
	}
	for _, c := range n.Content {
		if err := checkWhole(c); err != nil {
			return err
		}
	}
	return nil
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

// value returns the value of key in a mapping that has it.
func value(mapping *yaml.Node, key string) *yaml.Node {
	i := slices.IndexFunc(mapping.Content, func(n *yaml.Node) bool { return n.Value == key })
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
