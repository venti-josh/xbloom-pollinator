package brewlog

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

var began = time.Date(2026, 1, 2, 8, 30, 15, 0, time.Local)

func example(at time.Time) Record {
	r := Record{
		Started: at, Ended: at.Add(4 * time.Minute), By: Owner, Outcome: Finished, Revision: "abc",
		Recipe:  &recipe.Recipe{ID: "one", Name: "One", DoseG: 15, Grind: 60, RPM: 120, Pours: []recipe.Pour{{VolumeML: 45, TempC: 92, Pattern: recipe.Spiral, FlowRate: 3}}},
		Samples: Samples{Water: weights(0.1, 33, 10, fourPours), Cup: []Reading{{100, 0}, {200000, 231.25}}, Events: []Event{{MS: 0, Code: 0x1F57, State: 0x22}, {MS: 5, Code: 0x9C4B, Data: "0102"}}},
	}
	r.Derived = Derive(r.Samples, false)
	return r
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, s *Store, r Record) Record {
	t.Helper()
	r, err := s.Create(r)
	must(t, err)
	return r
}

func ids(list []Record) (out []string) {
	for _, r := range list {
		out = append(out, r.ID)
	}
	return out
}

func TestStoreKeepsARecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "brews")
	r := create(t, Open(dir), example(began))
	if r.ID != "2026-01-02-083015" || r.Version != Version {
		t.Errorf("id %q, version %d", r.ID, r.Version)
	}
	got, err := Open(dir).Get(r.ID)
	must(t, err)
	if !got.Started.Equal(r.Started) || !got.Ended.Equal(r.Ended) {
		t.Errorf("from %v to %v", got.Started, got.Ended)
	}
	want := r
	for i := range want.Samples.Water { // a file has hundredths
		want.Samples.Water[i].G = got.Samples.Water[i].G
	}
	got.Started, got.Ended = want.Started, want.Ended
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, want)
	}
}

func TestStoreListsNewestFirstWithoutSamples(t *testing.T) {
	s := Open(t.TempDir())
	a := create(t, s, example(began))
	c := create(t, s, example(began.Add(time.Hour)))
	b := create(t, s, example(began.Add(time.Minute)))
	list, unreadable, err := s.List()
	must(t, err)
	if want := []string{c.ID, b.ID, a.ID}; !slices.Equal(ids(list), want) || len(unreadable) > 0 {
		t.Fatalf("list = %v, unreadable %v, want %v", ids(list), unreadable, want)
	}
	if list[0].Samples.Water != nil || len(list[0].Derived.Pours) != 4 || list[0].Recipe.Name != "One" {
		t.Errorf("%+v", list[0])
	}
}

func TestStoreNeverOverwritesAnotherBrew(t *testing.T) {
	s := Open(t.TempDir())
	a, b := create(t, s, example(began)), create(t, s, example(began))
	if a.ID == b.ID {
		t.Fatalf("both are %q", a.ID)
	}
	list, _, _ := s.List()
	if want := []string{b.ID, a.ID}; !slices.Equal(ids(list), want) {
		t.Errorf("list = %v, want %v", ids(list), want)
	}
}

func TestStoreNamesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	good := create(t, s, example(began))
	data, err := os.ReadFile(filepath.Join(dir, good.ID+".json"))
	must(t, err)
	bad := map[string][]byte{
		"2026-01-01-000001.json": data[:len(data)/2],
		"2026-01-01-000002.json": bytes.Replace(data, []byte(`"version":1`), []byte(`"version":2`), 1),
		"2026-01-01-000003.json": nil,
		"shopping.json":          []byte(`{"milk": 2}`),
	}
	for name, data := range bad {
		must(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
	}
	for range 2 { // the second time from memory
		list, unreadable, err := Open(dir).List()
		must(t, err)
		if len(list) != 1 || len(unreadable) != len(bad) {
			t.Fatalf("list = %v, unreadable = %v", ids(list), unreadable)
		}
		for name := range bad {
			if !slices.Contains(unreadable, name) {
				t.Errorf("%s is not named", name)
			}
		}
	}
	if _, err := s.Get("2026-01-01-000001"); !errors.Is(err, ErrUnreadable) {
		t.Errorf("Get = %v", err)
	}
	for name, want := range bad {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s was changed: %v", name, err)
		}
	}
}

func TestStoreReadsAFieldItDoesNotKnow(t *testing.T) {
	dir := t.TempDir()
	r := create(t, Open(dir), example(began))
	path := filepath.Join(dir, r.ID+".json")
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, bytes.Replace(data, []byte(`"Grind":60`), []byte(`"Grind":60,"Later":{"a":1}`), 1), 0o600))
	got, err := Open(dir).Get(r.ID)
	must(t, err)
	if got.Recipe.Grind != 60 {
		t.Errorf("recipe = %+v", got.Recipe)
	}
}

func TestStoreEndsWhatARestartCutOff(t *testing.T) {
	dir := t.TempDir()
	r := example(began)
	r.Outcome, r.Ended, r.Derived = Running, time.Time{}, Derived{}
	r.Samples.Water = between(r.Samples.Water, 0, 60)
	r.Samples.Cup = r.Samples.Cup[:1]
	r = create(t, Open(dir), r)
	must(t, os.WriteFile(filepath.Join(dir, "."+r.ID+".json.tmp"), []byte("{"), 0o600))

	s := Open(dir)
	got, err := s.Get(r.ID)
	must(t, err)
	if got.Outcome != Incomplete || got.Reason == "" || !got.Ended.Equal(began.Add(time.Minute)) || len(got.Derived.Pours) != 1 {
		t.Errorf("%v %q, ended %v, %+v", got.Outcome, got.Reason, got.Ended, got.Derived)
	}
	list, _, err := s.List()
	must(t, err)
	if len(list) != 1 || list[0].Outcome != Incomplete || list[0].Derived.WaterG != got.Derived.WaterG {
		t.Errorf("listed as %+v", list)
	}
	if _, err := s.SetVerdict(r.ID, nil, ptr(3)); err != nil {
		t.Errorf("it can't be rated: %v", err)
	}
	if _, running := s.Running(); running {
		t.Error("it is still running")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*")); len(left) > 0 {
		t.Errorf("left over: %v", left)
	}
}

func ptr[T any](v T) *T { return &v }

// The end of a brew could not be saved, and the next one has begun.
func TestStoreHasOneRunningBrew(t *testing.T) {
	s := Open(t.TempDir())
	first := example(began)
	first.Outcome = Running
	first = create(t, s, first)
	s.Live(first)
	second := example(began.Add(time.Hour))
	second.Outcome = Running
	second = create(t, s, second)
	s.Live(second)
	list, _, err := s.List()
	must(t, err)
	if len(list) != 2 || list[0].Outcome != Running || list[1].Outcome != Incomplete {
		t.Errorf("list = %+v", list)
	}
}

func TestStoreRefusesNumbersNoBrewHas(t *testing.T) {
	s := Open(t.TempDir())
	r := example(began)
	r.Samples.Water = append(r.Samples.Water, Reading{MS: 1 << 60, G: 5})
	r = create(t, s, r)
	if _, err := s.Get(r.ID); !errors.Is(err, ErrUnreadable) {
		t.Errorf("err = %v", err)
	}
}

func TestStoreVerdict(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	r := create(t, s, example(began))
	_, err := s.SetVerdict(r.ID, ptr("Less sour."), ptr(4))
	must(t, err)
	_, err = s.SetVerdict(r.ID, nil, ptr(5))
	must(t, err)
	got, err := Open(dir).Get(r.ID)
	must(t, err)
	if got.Verdict != (Verdict{"Less sour.", 5}) || len(got.Samples.Water) != len(r.Samples.Water) || len(got.Samples.Events) != 2 {
		t.Errorf("%+v, %d readings", got.Verdict, len(got.Samples.Water))
	}
	_, err = s.SetVerdict(r.ID, ptr(""), ptr(0))
	must(t, err)
	if list, _, _ := s.List(); list[0].Verdict != (Verdict{}) {
		t.Errorf("list = %+v", list[0].Verdict)
	}
	for _, v := range []Verdict{{Rating: 6}, {Rating: -1}, {Note: strings.Repeat("x", MaxNote+1)}} {
		if _, err := s.SetVerdict(r.ID, &v.Note, &v.Rating); !errors.Is(err, ErrBadVerdict) {
			t.Errorf("%d, %d characters: %v", v.Rating, len(v.Note), err)
		}
	}
}

func TestStoreWhileABrewRuns(t *testing.T) {
	s := Open(t.TempDir())
	r := example(began)
	r.Outcome = Running
	r = create(t, s, r)
	r.Derived.WaterG = 99
	s.Live(r)
	if got, ok := s.Running(); !ok || got.Derived.WaterG != 99 {
		t.Errorf("Running = %+v, %v", got.Derived, ok)
	}
	if list, _, _ := s.List(); len(list) != 1 || list[0].Derived.WaterG != 99 || list[0].Samples.Water != nil {
		t.Errorf("list = %+v", list)
	}
	if _, err := s.SetVerdict(r.ID, nil, ptr(3)); !errors.Is(err, ErrRunning) {
		t.Errorf("SetVerdict = %v", err)
	}
	if err := s.Delete(r.ID); !errors.Is(err, ErrRunning) {
		t.Errorf("Delete = %v", err)
	}
	r.Outcome = Finished
	must(t, s.Put(r))
	if _, ok := s.Running(); ok {
		t.Error("it is still running")
	}
	_, err := s.SetVerdict(r.ID, nil, ptr(3))
	must(t, err)
}

func TestStoreDelete(t *testing.T) {
	s := Open(t.TempDir())
	r := create(t, s, example(began))
	must(t, s.Delete(r.ID))
	if _, err := s.Get(r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v", err)
	}
	if err := s.Delete(r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete = %v", err)
	}
}

func TestStoreStaysInItsFolder(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600))
	s := Open(filepath.Join(dir, "brews"))
	for _, id := range []string{"", ".", "..", "../state", "a/b", "state", "2026-01-02-083015/../../state"} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v", id, err)
		}
		if err := s.Delete(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Delete(%q) = %v", id, err)
		}
	}
}

func TestStoreThatCannotWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "brews")
	must(t, os.WriteFile(path, nil, 0o600)) // a file where the folder should be
	s := Open(path)
	r := example(began)
	r.Outcome = Running
	r, err := s.Create(r)
	if err == nil || r.ID == "" || s.Problem() == nil {
		t.Fatalf("Create = %q, %v; problem %v", r.ID, err, s.Problem())
	}
	s.Live(r)
	if got, err := s.Get(r.ID); err != nil || got.ID != r.ID {
		t.Errorf("the running one can't be seen: %v", err)
	}
	must(t, os.Remove(path))
	must(t, s.Put(r))
	if s.Problem() != nil {
		t.Errorf("problem = %v", s.Problem())
	}
}
