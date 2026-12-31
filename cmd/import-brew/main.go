// Command import-brew makes a record of a brew that Pollinator did not record
// itself, from two logs: the service's journal (journalctl -o json), which has the
// machine's states, and what the page's /events said, each line with its time
// before it. It was written for the first brew, which was before there were records.
package main

import (
	"bufio"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

func main() {
	journal := flag.String("journal", "", "the service's journal, as `file` of JSON lines")
	page := flag.String("page", "", "`file` of what /events said, with times")
	recipeFile := flag.String("recipe", "", "`file` of the recipe as it was brewed; its name is the recipe's id")
	zone := flag.String("zone", "Local", "time `zone` of the page's log, such as Europe/Paris")
	to := flag.String("to", "", "`folder` to put the record in")
	flag.Parse()
	if *journal == "" || *page == "" || *to == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*journal, *page, *recipeFile, *zone, *to); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(journal, page, recipeFile, zone, to string) error {
	at, err := time.LoadLocation(zone)
	if err != nil {
		return err
	}
	j, err := os.Open(journal)
	if err != nil {
		return err
	}
	defer j.Close()
	p, err := os.Open(page)
	if err != nil {
		return err
	}
	defer p.Close()
	r, err := record(j, p, at)
	if err != nil {
		return err
	}
	if recipeFile != "" {
		if err := addRecipe(&r, recipeFile); err != nil {
			return err
		}
	}
	store := brewlog.Open(to)
	list, _, err := store.List()
	if err != nil {
		return err
	}
	for _, old := range list {
		if old.Started.Equal(r.Started) {
			return fmt.Errorf("%s is this brew already", old.ID)
		}
	}
	if r, err = store.Create(r); err != nil {
		return err
	}
	fmt.Printf("%s: %d pours, %.0f g of water, %.0f g in the cup\n", r.ID, len(r.Derived.Pours), r.Derived.WaterG, r.Derived.CupG)
	return nil
}

// From docs/protocol.md.
const (
	stateReport = 0x1F57
	brewing     = 0x22
)

type state struct {
	at   time.Time
	code byte
}

type weights struct {
	at         time.Time
	water, cup float64
	byOwner    bool
}

var (
	stateLine  = regexp.MustCompile(`msg=machine code=0x([0-9a-f]{2})\b`)
	weightText = regexp.MustCompile(`^Water (\d+)(?: of \d+)? g · Cup (\d+) g$`)
)

func record(journal, page io.Reader, at *time.Location) (r brewlog.Record, err error) {
	states, err := readStates(journal)
	if err != nil {
		return r, err
	}
	seen, err := readWeights(page, at)
	if err != nil {
		return r, err
	}
	if len(seen) == 0 {
		return r, errors.New("the page's log has no weights")
	}
	// The brew is the one that was running at the first weight.
	first := -1
	for i, s := range states {
		if s.code == brewing && !s.at.After(seen[0].at) {
			first = i
		}
	}
	if first < 0 {
		return r, errors.New("the journal has no brew before the first weight")
	}
	r = brewlog.Record{Started: states[first].at, Imported: true, Outcome: brewlog.Incomplete}
	ms := func(t time.Time) int64 { return t.Sub(r.Started).Milliseconds() }
	r.Reason = fmt.Sprintf("The weights of the first %d seconds were not kept.", ms(seen[0].at)/1000)
	r.Ended = seen[len(seen)-1].at
	for _, s := range states[first:] {
		r.Samples.Events = append(r.Samples.Events, brewlog.Event{MS: ms(s.at), Code: stateReport, State: s.code})
		if s.code != brewing {
			r.Ended = s.at
			break
		}
	}
	for _, w := range seen {
		if w.at.After(r.Ended) {
			break
		}
		if w.byOwner {
			r.By = brewlog.Owner
		}
		r.Samples.Water = append(r.Samples.Water, brewlog.Reading{MS: ms(w.at), G: w.water})
		r.Samples.Cup = append(r.Samples.Cup, brewlog.Reading{MS: ms(w.at), G: w.cup})
	}
	r.Derived = brewlog.Derive(r.Samples, false)
	return r, nil
}

func readStates(journal io.Reader) (list []state, err error) {
	for lines := scanner(journal); ; {
		if !lines.Scan() {
			return list, lines.Err()
		}
		var entry struct {
			At      string `json:"__REALTIME_TIMESTAMP"`
			Message any    `json:"MESSAGE"` // an array if it is not text
		}
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			return nil, fmt.Errorf("the journal: %w", err)
		}
		text, _ := entry.Message.(string)
		m := stateLine.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		micros, err := strconv.ParseInt(entry.At, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the journal: %w", err)
		}
		code, _ := strconv.ParseUint(m[1], 16, 8)
		list = append(list, state{time.UnixMicro(micros), byte(code)})
	}
}

func readWeights(page io.Reader, at *time.Location) (list []weights, err error) {
	for lines := scanner(page); ; {
		if !lines.Scan() {
			return list, lines.Err()
		}
		when, data, ok := strings.Cut(lines.Text(), " data: ")
		if !ok {
			continue
		}
		var status struct{ Weights, Brew string }
		if json.Unmarshal([]byte(data), &status) != nil {
			continue // cut off when the log was stopped
		}
		m := weightText.FindStringSubmatch(status.Weights)
		if m == nil {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02T15:04:05.999", when, at)
		if err != nil {
			return nil, fmt.Errorf("the page's log: %w", err)
		}
		water, _ := strconv.ParseFloat(m[1], 64)
		cup, _ := strconv.ParseFloat(m[2], 64)
		list = append(list, weights{t, water, cup, strings.Contains(status.Brew, "started by you")})
	}
}

func scanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(nil, 1<<20)
	return s
}

func addRecipe(r *brewlog.Record, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	c, err := recipe.Parse(data)
	if err != nil {
		return err
	}
	c.ID = strings.TrimSuffix(filepath.Base(path), ".yaml")
	r.Recipe = &c
	r.Revision = fmt.Sprintf("%x", sha1.Sum(append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...))) // git's name for the file
	return nil
}
