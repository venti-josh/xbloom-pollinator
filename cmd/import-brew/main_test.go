package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// logs makes up what was kept of a brew that began at start: 40, 60 and 100 g, first
// weighed when 5 g had run.
func logs(start time.Time) (journal, page string) {
	var j, p strings.Builder
	state := func(at time.Time, code int) {
		fmt.Fprintf(&j, `{"__REALTIME_TIMESTAMP":"%d","MESSAGE":"level=INFO msg=machine code=%#02x"}`+"\n", at.UnixMicro(), code)
	}
	state(start.Add(-time.Hour), 0x22) // another brew
	state(start.Add(-50*time.Minute), 0x24)
	fmt.Fprintln(&j, `{"__REALTIME_TIMESTAMP":"1","MESSAGE":[27,91]}`)
	state(start.Add(-3*time.Second), 0x1e)
	state(start, 0x22)
	fmt.Fprintln(&p, start.Format("2006-01-02T15:04:05")+" -- stream opened")
	at, water := start.Add(32*time.Second), 5
	tell := func(weights string) {
		fmt.Fprintf(&p, "%s data: {\"brew\":\"Made up · started by you at 09:00\",\"weights\":%q}\n%[1]s \n", at.Format("2006-01-02T15:04:05.000"), weights)
		at = at.Add(time.Second)
	}
	for _, to := range []int{40, 100, 200} {
		for ; water < to; water = min(water+3, to) {
			tell(fmt.Sprintf("Water %d of 200 g · Cup %d g", water, water/2))
		}
		for range 12 {
			tell(fmt.Sprintf("Water %d of 200 g · Cup %d g", water, water/2))
		}
	}
	state(at, 0x24)
	tell("Water 200 of 200 g · Cup 100 g") // of after the end
	fmt.Fprint(&p, at.Format("2006-01-02T15:04:05.000")+` data: {"brew":"Ma`)
	return j.String(), p.String()
}

func TestImport(t *testing.T) {
	dir := t.TempDir()
	zone, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 2, 9, 0, 0, 0, zone)
	journal, page := logs(start)
	lib, err := library.Open(filepath.Join(dir, "recipes"))
	if err != nil {
		t.Fatal(err)
	}
	made, err := lib.Save(recipe.Recipe{Name: "Made up", DoseG: 12, Grind: 60, RPM: 120, Pours: []recipe.Pour{
		{VolumeML: 40, TempC: 92, Pattern: recipe.Spiral, PauseS: 12, FlowRate: 3},
		{VolumeML: 160, TempC: 92, Pattern: recipe.Spiral, FlowRate: 3},
	}}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := lib.Get(made.ID)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	again := func() error {
		return run(write("journal", journal), write("page", page), filepath.Join(dir, "recipes", saved.Recipe.ID+".yaml"), "Europe/Paris", filepath.Join(dir, "brews"))
	}
	if err := again(); err != nil {
		t.Fatal(err)
	}
	if err := again(); err == nil {
		t.Error("the same brew was imported twice")
	}
	store := brewlog.Open(filepath.Join(dir, "brews"))
	list, _, err := store.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("%d records, %v", len(list), err)
	}
	b, err := store.Get(list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Imported || b.Outcome != brewlog.Incomplete || b.Reason != "The weights of the first 32 seconds were not kept." || b.By != brewlog.Owner || !b.Started.Equal(start) {
		t.Errorf("record = %+v", b)
	}
	if b.Recipe == nil || b.Recipe.ID != saved.Recipe.ID || b.Revision != saved.Revision {
		t.Errorf("recipe = %+v, revision %s, want %s", b.Recipe, b.Revision, saved.Revision)
	}
	if first := b.Samples.Water[0]; first.MS != 32000 || first.G != 5 {
		t.Errorf("the first weight is %+v: nothing may be made up before it", first)
	}
	if n := len(b.Derived.Pours); n != 3 || b.Derived.WaterG != 200 || b.Derived.CupG != 100 {
		t.Errorf("derived = %+v", b.Derived)
	}
	if e := b.Samples.Events; len(e) != 2 || e[0].State != 0x22 || e[1].State != 0x24 {
		t.Errorf("events = %+v", e)
	}
}

func TestImportWithoutABrew(t *testing.T) {
	_, page := logs(time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC))
	if _, err := record(strings.NewReader(""), strings.NewReader(page), time.UTC); err == nil {
		t.Error("no brew in the journal, and no error")
	}
	if _, err := record(strings.NewReader(""), strings.NewReader(""), time.UTC); err == nil {
		t.Error("no weights, and no error")
	}
}
