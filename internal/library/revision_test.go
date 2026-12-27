package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

func get(t *testing.T, l *Library, id string) Entry {
	t.Helper()
	e, err := l.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// conflict fails unless err is a conflict naming current, "" for none.
func conflict(t *testing.T, err error, current string) *ConflictError {
	t.Helper()
	var c *ConflictError
	if !errors.As(err, &c) {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if c.Current.Revision != current {
		t.Fatalf("conflict names %q, want %q", c.Current.Revision, current)
	}
	return c
}

func ground(r recipe.Recipe, grind int) recipe.Recipe {
	r.Grind = grind
	return r
}

func TestRevisionFollowsTheContent(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	first := get(t, l, "one").Revision
	entries, err := l.List()
	if err != nil || len(first) != 40 || entries[0].Revision != first {
		t.Fatalf("Get %q, List %+v, %v", first, entries, err)
	}
	save(t, l, ground(r, 30))
	if got := get(t, l, "one").Revision; got == first {
		t.Fatal("the same revision after a change")
	}
	save(t, l, r)
	if got := get(t, l, "one").Revision; got != first {
		t.Fatalf("revision of the same content = %q, want %q", got, first)
	}
	write(t, filepath.Join(dir, "x.yaml"), []byte("{{{ garbage"))
	if e := get(t, l, "x"); e.ParseError == "" || len(e.Revision) != 40 {
		t.Fatalf("Get(x) = %+v", e)
	}
}

func TestSaveIf(t *testing.T) {
	l, dir := open(t)
	made, err := l.SaveIf(sample("One"), "", "owner")
	if err != nil || made.Recipe.ID != "one" || made.Revision != get(t, l, "one").Revision {
		t.Fatalf("new: %+v, %v", made, err)
	}
	next, err := l.SaveIf(ground(made.Recipe, 30), made.Revision, "agent:helper")
	if err != nil || next.Recipe.Grind != 30 || next.Revision != get(t, l, "one").Revision || next.Revision == made.Revision {
		t.Fatalf("update: %+v, %v", next, err)
	}
	for _, base := range []string{made.Revision, "", "HEAD", "../../x", next.Revision[:7], strings.ToUpper(next.Revision),
		history(t, l, "one")[0].Hash, "a\x00b", strings.Repeat("f", 4000)} {
		_, err := l.SaveIf(ground(made.Recipe, 40), base, "owner")
		c := conflict(t, err, next.Revision)
		if c.ID != "one" || c.Current.Recipe.Grind != 30 {
			t.Fatalf("conflict = %+v", c)
		}
	}
	if get(t, l, "one").Recipe.Grind != 30 || commits(t, dir) != 2 {
		t.Fatal("a refused save changed something")
	}
	clean(t, dir)
}

func TestSaveIfOfWhatIsThereSucceedsWhateverItsBase(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	old := get(t, l, "one").Revision
	save(t, l, ground(r, 30))
	// A hand-written file, not recorded yet: an identical save records it, as any
	// change does, and adds nothing of its own.
	path := filepath.Join(dir, "one.yaml")
	text := "# mine\n" + string(ground(r, 30).YAML())
	write(t, path, []byte(text))
	now := get(t, l, "one").Revision
	for _, base := range []string{now, old, "", "nonsense"} {
		e, err := l.SaveIf(ground(r, 30), base, "owner")
		if err != nil || e.Revision != now {
			t.Fatalf("base %q: %+v, %v", base, e, err)
		}
	}
	if read(t, path) != text || commits(t, dir) != 3 || !inHistory(t, l, dir, "one", text) {
		t.Fatalf("%d commits", commits(t, dir))
	}
}

func TestSaveIfAfterADeletion(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	base := get(t, l, "one").Revision
	if err := l.Delete("one", "owner"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{base, "nonsense"} {
		_, err := l.SaveIf(ground(r, 30), b, "owner")
		conflict(t, err, "")
	}
	if _, err := l.SaveIf(r, "", "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SaveIf with no base of no recipe = %v", err)
	}
	if entries, _ := l.List(); len(entries) != 0 || commits(t, dir) != 2 {
		t.Fatal("the recipe came back")
	}
}

func TestSaveIfRefusesWhatSaveRefuses(t *testing.T) {
	l, _ := open(t)
	for _, id := range []string{"..", "../secret", "a/b", "One", ".git", strings.Repeat("a", 65)} {
		if _, err := l.SaveIf(named(id, "x"), "", "owner"); !errors.Is(err, ErrBadID) {
			t.Errorf("SaveIf(%q) = %v", id, err)
		}
		if err := l.DeleteIf(id, "", "owner"); !errors.Is(err, ErrBadID) {
			t.Errorf("DeleteIf(%q) = %v", id, err)
		}
		if _, err := l.RestoreIf(id, "abc", "", "owner"); !errors.Is(err, ErrBadID) {
			t.Errorf("RestoreIf(%q) = %v", id, err)
		}
	}
	var invalid *recipe.InvalidError
	if _, err := l.SaveIf(ground(sample("One"), 99), "", "owner"); !errors.As(err, &invalid) {
		t.Errorf("invalid: %v", err)
	}
	if _, err := l.SaveIf(sample("One"), "", "someone"); err == nil {
		t.Error("accepted an author")
	}
	// A base for a recipe that has no ID yet is a mistake by the caller.
	if _, err := l.SaveIf(sample("One"), strings.Repeat("0", 40), "owner"); err == nil {
		t.Error("accepted a base without an ID")
	}
	if entries, _ := l.List(); len(entries) != 0 {
		t.Error("something was written")
	}
}

func TestTwoSaversFromTheSameBase(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	for round := range 10 {
		base := get(t, l, "one").Revision
		var wg sync.WaitGroup
		var saved [2]Entry
		var errs [2]error
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				saved[i], errs[i] = l.SaveIf(ground(r, 1+2*round+i), base, "owner")
			}()
		}
		wg.Wait()
		winner := 0
		if errs[0] != nil {
			winner = 1
		}
		if errs[winner] != nil {
			t.Fatalf("nobody won: %v", errs)
		}
		c := conflict(t, errs[1-winner], saved[winner].Revision)
		if c.Current.Recipe.Grind != 1+2*round+winner || get(t, l, "one").Revision != saved[winner].Revision {
			t.Fatalf("conflict = %+v", c)
		}
	}
	if n := commits(t, dir); n != 11 {
		t.Fatalf("%d commits", n)
	}
}

func TestDeleteIf(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	old := get(t, l, "one").Revision
	save(t, l, ground(r, 30))
	now := get(t, l, "one").Revision
	for _, base := range []string{old, "", "nonsense"} {
		conflict(t, l.DeleteIf("one", base, "owner"), now)
	}
	if get(t, l, "one").Revision != now || commits(t, dir) != 2 {
		t.Fatal("a refused delete changed something")
	}
	if err := l.DeleteIf("one", now, "agent:helper"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Get("one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get = %v", err)
	}
	conflict(t, l.DeleteIf("one", now, "owner"), "")
	if err := l.DeleteIf("one", "", "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteIf of nothing = %v", err)
	}
	clean(t, dir)
}

// Somebody edits from the version another is deleting: one of them is told.
func TestDeleteAgainstEdit(t *testing.T) {
	l, _ := open(t)
	for round := range 10 {
		r := save(t, l, sample("One"))
		base := get(t, l, r.ID).Revision
		var wg sync.WaitGroup
		var saved Entry
		var saveErr, deleteErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			saved, saveErr = l.SaveIf(ground(r, 30), base, "owner")
		}()
		go func() {
			defer wg.Done()
			deleteErr = l.DeleteIf(r.ID, base, "owner")
		}()
		wg.Wait()
		switch {
		case saveErr == nil:
			conflict(t, deleteErr, saved.Revision)
		case deleteErr == nil:
			conflict(t, saveErr, "")
		default:
			t.Fatalf("round %d: %v, %v", round, saveErr, deleteErr)
		}
	}
}

func TestRestoreIf(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	first := history(t, l, "one")[0].Hash
	firstRevision := get(t, l, "one").Revision
	save(t, l, ground(r, 30))
	seen := get(t, l, "one").Revision
	save(t, l, ground(r, 40))
	now := get(t, l, "one").Revision
	for _, base := range []string{seen, "", "nonsense", firstRevision} {
		_, err := l.RestoreIf("one", first, base, "owner")
		conflict(t, err, now)
	}
	if get(t, l, "one").Revision != now || commits(t, dir) != 3 {
		t.Fatal("a refused restore changed something")
	}
	e, err := l.RestoreIf("one", first, now, "agent:helper")
	if err != nil || e.Revision != firstRevision || e.Recipe.Grind != 50 {
		t.Fatalf("RestoreIf = %+v, %v", e, err)
	}
	// What is there already: a success, whatever the base.
	for _, base := range []string{now, "", "nonsense"} {
		if e, err := l.RestoreIf("one", first, base, "owner"); err != nil || e.Revision != firstRevision {
			t.Fatalf("RestoreIf(%q) = %+v, %v", base, e, err)
		}
	}
	if n := commits(t, dir); n != 4 {
		t.Fatalf("%d commits", n)
	}

	// A deleted recipe has no revision.
	if err := l.Delete("one", "owner"); err != nil {
		t.Fatal(err)
	}
	_, err = l.RestoreIf("one", first, firstRevision, "owner")
	conflict(t, err, "")
	if e, err := l.RestoreIf("one", first, "", "owner"); err != nil || e.Revision != firstRevision {
		t.Fatalf("RestoreIf = %+v, %v", e, err)
	}
	for _, hash := range []string{"", "HEAD", first[:7], strings.Repeat("0", 40), "../x"} {
		if _, err := l.RestoreIf("one", hash, firstRevision, "owner"); !errors.Is(err, ErrNotFound) {
			t.Errorf("RestoreIf(%q) = %v", hash, err)
		}
	}
	clean(t, dir)
}

// conditional are the three changes made from the revision they are given.
var conditional = map[string]func(l *Library, oldest, base string) error{
	"save": func(l *Library, _, base string) error {
		_, err := l.SaveIf(named("a", "From the app"), base, "owner")
		return err
	},
	"delete": func(l *Library, _, base string) error { return l.DeleteIf("a", base, "owner") },
	"restore": func(l *Library, oldest, base string) error {
		_, err := l.RestoreIf("a", oldest, base, "owner")
		return err
	},
}

func TestHandEditIsAChange(t *testing.T) {
	edit := "# by hand\n" + string(sample("By hand").YAML())
	// When the owner saves his file: before the call, while outside changes are
	// being recorded, or just as the file is about to be replaced.
	moments := map[string]func(l *Library, edit func()){
		"before": func(_ *Library, edit func()) { edit() },
		"during the sweep": func(l *Library, edit func()) {
			l.onSweep = func() func() { return func() { l.onSweep = nil; edit() } }
		},
		"at the rename": func(l *Library, edit func()) {
			l.beforeRename = func() { l.beforeRename = nil; edit() }
		},
	}
	for name, change := range conditional {
		for moment, arrange := range moments {
			t.Run(name+" "+moment, func(t *testing.T) {
				l, dir, path, oldest := twoVersions(t)
				base := get(t, l, "a").Revision
				arrange(l, func() { write(t, path, []byte(edit)) })
				conflict(t, change(l, oldest, base), blobHash([]byte(edit)).String())
				if read(t, path) != edit {
					t.Fatal("the hand edit was written over")
				}
				save(t, l, sample("Later"))
				if !inHistory(t, l, dir, "a", edit) {
					t.Fatal("the hand edit is not in history")
				}
				clean(t, dir)
			})
		}
		t.Run(name+" removed", func(t *testing.T) {
			l, _, path, oldest := twoVersions(t)
			base := get(t, l, "a").Revision
			l.beforeRename = func() { l.beforeRename = nil; remove(t, path) }
			conflict(t, change(l, oldest, base), "")
		})
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
