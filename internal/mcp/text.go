package mcp

import (
	"strings"
	"unicode"
)

const maxClientName = 64 // characters

// What can't be seen: control and format characters, line separators, variation
// selectors, and the fillers and reserved code points that draw nothing. A person
// would not notice them in a name, but the next agent would read them.
var invisible = []*unicode.RangeTable{
	unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
	unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point,
}

// oneLine is text without what can't be seen, on one line.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		switch {
		case unicode.IsSpace(c):
			return ' '
		case unicode.In(c, invisible...):
			return -1
		}
		return c
	}, s))
}

// lines is oneLine for text that may have several.
func lines(s string) string {
	parts := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, p := range parts {
		parts[i] = oneLine("." + p)[1:] // the dot keeps the indent
	}
	return strings.Trim(strings.Join(parts, "\n"), "\n")
}

// clientName is what a client calls itself, as it can stand in a commit's author.
func clientName(s string) string {
	name := []rune(strings.Join(strings.Fields(strings.Map(func(c rune) rune {
		if c == '<' || c == '>' || c == unicode.ReplacementChar {
			return -1
		}
		return c
	}, oneLine(s))), " "))
	return strings.TrimSpace(string(name[:min(len(name), maxClientName)]))
}
