// Package share imports a recipe from an xBloom share link, as described in
// docs/protocol.md, "Share links". The link and the reply are both untrusted.
package share

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// What Fetch can fail with. Each reads as it is, for the person making coffee.
var (
	ErrNotShareLink = errors.New("That is not an xBloom share link.")
	ErrUnreachable  = errors.New("xBloom couldn't be reached. Try again later.")
	ErrNoRecipe     = errors.New("xBloom has no recipe for that link.")
	ErrUnreadable   = errors.New("xBloom's answer couldn't be read.")
	ErrTea          = errors.New("That is a tea recipe. Only coffee recipes can be imported.")
)

const (
	linkHost = "share-h5.xbloom.com" // the only host share links are on
	endpoint = "https://client-api.xbloom.com/RecipeDetail.html"

	maxText  = 4096 // bytes of pasted text
	maxReply = 1 << 20
	maxPours = 100 // the machine holds 31
	maxName  = 80  // characters
)

// spiralNote goes with any pour xBloom calls 2.
const spiralNote = "xBloom may store ring pours as spiral. Check the pour patterns."

var timeout = 10 * time.Second // for the whole exchange; tests shorten it

var idPattern = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{1,128}$`)

// Fetch reads the recipe an xBloom share link points to. text is the link, or
// a sentence holding it. c, which may be nil, carries the request.
//
// A recipe that breaks our limits is returned with a nil error, so that it can
// be opened and corrected: call Validate. A value xBloom did not give, or gave
// in a form that cannot be taken over exactly, is left where Validate refuses
// it, and Notes says what happened. Errors are only for what could not be read.
func Fetch(ctx context.Context, text string, c *http.Client) (recipe.Recipe, error) {
	r, notes, err := FetchNotes(ctx, text, c)
	var lines []string
	for _, n := range notes {
		lines = append(lines, n.Text)
	}
	r.Notes = strings.Join(lines, "\n")
	return r, err
}

// Note is one thing to know about a recipe that was read.
type Note struct {
	Text string
	Pour int // the number of the pour it is about, from 1, or 0
	// Differs is set if xBloom's recipe does something that this one leaves out,
	// so that the coffee will differ however well the values are corrected.
	Differs bool
}

// FetchNotes is Fetch with the notes apart, and the recipe's Notes empty.
func FetchNotes(ctx context.Context, text string, c *http.Client) (recipe.Recipe, []Note, error) {
	id, ok := shareID(text)
	if !ok {
		return recipe.Recipe{}, nil, ErrNotShareLink
	}
	body, err := post(ctx, id, c)
	if err != nil {
		return recipe.Recipe{}, nil, err
	}
	return read(body)
}

// shareID finds the share link in text and returns its id.
func shareID(text string) (string, bool) {
	if len(text) > maxText {
		return "", false
	}
	for _, word := range strings.Fields(text) {
		// The first "://" is the word's own address; a later one is inside it.
		at := strings.Index(word, "://")
		if at < 0 {
			continue
		}
		start := at
		for start > 0 && isASCIILetter(word[start-1]) {
			start--
		}
		if !strings.EqualFold(word[start:at], "https") || start > 0 && strings.IndexByte("=/&%?.+-", word[start-1]) >= 0 {
			continue
		}
		u, err := url.Parse(strings.TrimRight(word[start:], `.,;:!?)]}>"'。，、！？）】」`))
		// The length test keeps out letters that only fold to ASCII ones.
		if err != nil || u.User != nil || len(u.Host) != len(linkHost) || !strings.EqualFold(u.Host, linkHost) ||
			u.Path != "" && u.Path != "/" {
			continue
		}
		for _, part := range strings.Split(u.RawQuery, "&") {
			if raw, found := strings.CutPrefix(part, "id="); found {
				// PathUnescape, so that a "+" stays a "+".
				id, err := url.PathUnescape(raw)
				return id, err == nil && idPattern.MatchString(id)
			}
		}
	}
	return "", false
}

func isASCIILetter(b byte) bool { return 'a' <= b|0x20 && b|0x20 <= 'z' }

// post asks xBloom for the recipe with this id.
func post(ctx context.Context, id string, c *http.Client) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// These two fixed values are what xBloom's own share page sends.
	ask, err := json.Marshal(map[string]any{"tableIdOfRSA": id, "interfaceVersion": 19700101, "skey": "testskey"})
	if err != nil {
		return nil, ErrUnreachable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(ask))
	if err != nil {
		return nil, ErrUnreachable
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Referer", "https://"+linkHost+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	var client http.Client
	if c != nil {
		client = *c // a copy: the caller's stays as it is
	}
	client.Jar = nil // nothing about the owner goes with the request
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrUnreachable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, ErrUnreachable
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err != nil {
		return nil, ErrUnreachable
	}
	if len(body) > maxReply {
		return nil, ErrUnreadable
	}
	return body, nil
}

// read maps xBloom's reply to a recipe.
func read(body []byte) (recipe.Recipe, []Note, error) {
	var reply struct {
		Result   string         `json:"result"`
		RecipeVo map[string]any `json:"recipeVo"`
	}
	switch err := json.Unmarshal(body, &reply); {
	case err != nil || reply.Result == "":
		return recipe.Recipe{}, nil, ErrUnreadable
	case reply.Result != "success" || reply.RecipeVo == nil:
		return recipe.Recipe{}, nil, ErrNoRecipe
	}
	vo := reply.RecipeVo
	if vo["cupType"] == 4.0 {
		return recipe.Recipe{}, nil, ErrTea
	}
	pours, ok := pourList(vo)
	if !ok {
		return recipe.Recipe{}, nil, ErrUnreadable
	}

	var notes []Note
	pour := 0 // the one being read
	note := func(format string, args ...any) {
		notes = append(notes, Note{Text: fmt.Sprintf(format, args...), Pour: pour})
	}
	differs := func(format string, args ...any) {
		note(format, args...)
		notes[len(notes)-1].Differs = true
	}
	// number is m[key] if it is a number, and says so if it is not.
	number := func(m map[string]any, key, what string) (float64, bool) {
		n, ok := m[key].(float64)
		if !ok {
			note("xBloom gave no %s.", what)
		}
		return n, ok
	}
	// whole is m[key] if it is a whole number; otherwise missing, which must
	// be a value Validate refuses.
	whole := func(m map[string]any, key, what string, missing int) int {
		n, ok := number(m, key, what)
		if !ok {
			return missing
		}
		if n != math.Trunc(n) || math.Abs(n) > 1e9 {
			note("xBloom's %s is %g, which can't be taken over exactly.", what, n)
			return missing
		}
		return int(n)
	}

	var r recipe.Recipe
	name, _ := vo["theName"].(string)
	var cut bool
	if r.Name, cut = cleanName(name); cut {
		note("The name was shortened to %d characters.", maxName)
	}
	r.DoseG, _ = number(vo, "dose", "dose")
	r.Grind = grind(vo, note, whole)
	r.RPM = whole(vo, "rpm", "RPM", -1)
	// cupType 4, tea, is refused above.
	switch vo["cupType"] {
	case nil, 2.0: // the Omni dripper
	case 1.0:
		r.Cup = recipe.OtherCup
		differs("xBloom's version is for an xPod, which can't be set here: the dials would not know it as one.")
	default:
		r.Cup = recipe.OtherCup
	}

	total, spiral := 0.0, false
	var boiling, room []int                      // the pours
	r.Pours = make([]recipe.Pour, 0, len(pours)) // not nil, as read back from YAML
	for i, p := range pours {
		pour = i + 1
		what := func(s string) string { return fmt.Sprintf("%s for pour %d", s, i+1) }
		out := recipe.Pour{
			VolumeML: whole(p, "volume", what("water volume"), 0),
			TempC:    whole(p, "temperature", what("temperature"), 0),
			PauseS:   whole(p, "pausing", what("pause"), -1),
		}
		out.FlowRate, _ = number(p, "flowRate", what("flow rate"))
		total += float64(out.VolumeML)

		// The share page shows these two names instead of the number.
		if out.TempC > 95 {
			boiling = append(boiling, i+1)
		} else if out.TempC != 0 && out.TempC < 40 {
			room = append(room, i+1)
		}

		// The codes, inferred from the pictures the share page draws for them.
		switch p["pattern"] {
		case 1.0:
			out.Pattern = recipe.Center
		case 2.0:
			out.Pattern, spiral = recipe.Spiral, true
		case 3.0:
			out.Pattern = recipe.Ring
		default:
			note("The pattern of pour %d is not one this app knows. Choose one.", i+1)
		}

		// 1 is yes, 2 is no.
		switch p["isEnableVibrationAfter"] {
		case 1.0:
			out.Agitate = true
		case 2.0:
		default:
			note("xBloom didn't say whether to agitate after pour %d. It is off here.", i+1)
		}
		switch p["isEnableVibrationBefore"] {
		case 1.0:
			out.AgitateBefore = true
		case 2.0:
		default:
			note("xBloom didn't say whether to agitate before pour %d. It is off here.", i+1)
		}
		r.Pours = append(r.Pours, out)
	}
	pour = 0

	if spiral {
		note(spiralNote)
	}

	switch vo["isEnableBypassWater"] {
	case 2.0:
	case 1.0:
		ml, _ := number(vo, "bypassVolume", "bypass volume")
		temp, _ := number(vo, "bypassTemp", "bypass temperature")
		r.Bypass = recipe.Bypass{VolumeML: int(ml), TempC: int(temp)}
		wrong := func(e recipe.FieldError) bool { return strings.HasPrefix(e.Field, "bypass.") }
		if ml == math.Trunc(ml) && temp == math.Trunc(temp) && r.Bypass != (recipe.Bypass{}) && !slices.ContainsFunc(r.Validate(), wrong) {
			break
		}
		r.Bypass = recipe.Bypass{}
		differs("xBloom's version adds %g ml of bypass water at %g °C, not included here.", ml, temp)
	default:
		note("xBloom didn't say whether this recipe adds bypass water. None is added here.")
	}

	if boiling != nil {
		differs("xBloom's version uses boiling water for %s, which can't be set here.", which(boiling))
	}
	if room != nil {
		differs("xBloom's version uses water at room temperature for %s, which can't be set here.", which(room))
	}

	// Ratio stays unset: the pours and dose decide what is brewed.
	if said, ok := vo["grandWater"].(float64); ok && r.DoseG > 0 && total > 0 && math.Abs(said-total/r.DoseG) > 0.05+1e-9 {
		note("xBloom gives the ratio as 1:%g, but the pours make 1:%.1f. The pours are what is brewed.", said, total/r.DoseG)
	}
	return r, notes, nil
}

// which names pours, as "pours 1, 2 and 4".
func which(pours []int) string {
	text := fmt.Sprint(pours[0])
	for i, n := range pours[1:] {
		if i == len(pours)-2 {
			text += fmt.Sprintf(" and %d", n)
		} else {
			text += fmt.Sprintf(", %d", n)
		}
	}
	if len(pours) == 1 {
		return "pour " + text
	}
	return "pours " + text
}

// grind is the grind size, 0 only if xBloom says the grinder is off.
func grind(vo map[string]any, note func(string, ...any), whole func(map[string]any, string, string, int) int) int {
	switch vo["isSetGrinderSize"] {
	case 2.0:
		note("xBloom has the grinder off for this recipe: use ground coffee.")
		return 0
	case 1.0:
	default:
		note("xBloom didn't say whether the grinder is on.")
	}
	g := whole(vo, "grinderSize", "grind size", -1)
	if g == 0 {
		note("xBloom's grind size is 0 with the grinder on.")
		return -1
	}
	return g
}

// pourList returns the pours: the list the share page shows, or else the same
// as JSON inside a string. No pours at all cannot be read; an empty list can.
func pourList(vo map[string]any) ([]map[string]any, bool) {
	list, ok := vo["pourList"].([]any)
	if vo["pourList"] == nil {
		text, _ := vo["pourDataJSONStr"].(string)
		ok = json.Unmarshal([]byte(text), &list) == nil && list != nil
	}
	if !ok || len(list) > maxPours {
		return nil, false
	}
	pours := make([]map[string]any, len(list))
	for i, p := range list {
		if pours[i], ok = p.(map[string]any); !ok || pours[i] == nil {
			return nil, false
		}
	}
	return pours, true
}

// What can't be seen: control and format characters (bidi controls, zero-width
// ones and the tags that spell hidden text), line separators, variation
// selectors, and the fillers and reserved code points that draw nothing.
var invisible = []*unicode.RangeTable{
	unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
	unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point,
}

// cleanName drops invisible characters, which a person would not see in a name
// but an agent would read, trims, and cuts to maxName characters.
func cleanName(s string) (name string, cut bool) {
	s = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.In(c, invisible...) {
			return -1
		}
		return c
	}, s))
	if runes := []rune(s); len(runes) > maxName {
		return strings.TrimSpace(string(runes[:maxName])), true
	}
	return s, false
}
