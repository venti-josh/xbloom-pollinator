package library

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func deleted(t *testing.T, l *Library) []Deletion {
	t.Helper()
	list, err := l.Deleted()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func deletedIDs(t *testing.T, l *Library) []string {
	t.Helper()
	ids := []string{}
	for _, d := range deleted(t, l) {
		ids = append(ids, d.ID)
	}
	return ids
}

func del(t *testing.T, l *Library, id, author string) {
	t.Helper()
	if err := l.Delete(id, author); err != nil {
		t.Fatal(err)
	}
}

func TestDeleted(t *testing.T) {
	l, dir := open(t)
	if got := deleted(t, l); len(got) != 0 {
		t.Fatalf("Deleted of an empty library = %+v", got)
	}
	r := save(t, l, sample("One"))
	r.Name = "One, renamed"
	save(t, l, ground(r, 30))
	save(t, l, sample("Two"))
	save(t, l, sample("Kept"))
	if got := deleted(t, l); len(got) != 0 {
		t.Fatalf("Deleted = %+v", got)
	}
	before := time.Now().Add(-time.Minute)
	del(t, l, "one", "agent:helper")
	del(t, l, "two", "owner")
	n := commits(t, dir)

	got := deleted(t, l)
	if len(got) != 2 || got[0].ID != "two" || got[1].ID != "one" { // newest first
		t.Fatalf("Deleted = %+v", got)
	}
	one := got[1]
	if one.Name != "One, renamed" || one.Author != "agent:helper" || one.When.Before(before) || one.When.After(time.Now()) {
		t.Fatalf("Deleted = %+v", one)
	}
	if commits(t, dir) != n {
		t.Fatal("listing wrote to history")
	}
	if e, err := l.GetVersion("one", one.Version); err != nil || e.Recipe.Grind != 30 {
		t.Fatalf("GetVersion = %+v, %v", e, err)
	}
	if _, err := l.RestoreIf("one", one.Version, "", "owner"); err != nil {
		t.Fatal(err)
	}
	if ids := deletedIDs(t, l); !slices.Equal(ids, []string{"two"}) {
		t.Fatalf("after a restore: %v", ids)
	}
	// Created again under that id.
	if id := save(t, l, sample("Two")).ID; id != "two" {
		t.Fatalf("ID = %q", id)
	}
	if ids := deletedIDs(t, l); len(ids) != 0 {
		t.Fatalf("after creating it again: %v", ids)
	}
	del(t, l, "two", "agent:again")
	if got := deleted(t, l); len(got) != 1 || got[0].Author != "agent:again" {
		t.Fatalf("Deleted = %+v", got)
	}
}

func TestDeletedByHand(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	save(t, l, sample("Two"))
	path := filepath.Join(dir, "one.yaml")
	text := "# mine\n" + read(t, path)
	write(t, path, []byte(text)) // never recorded, then removed
	save(t, l, sample("Three"))
	remove(t, path)
	got := deleted(t, l)
	if len(got) != 1 || got[0].ID != "one" || got[0].Author != "owner" || got[0].When.IsZero() {
		t.Fatalf("Deleted = %+v", got)
	}
	clean(t, dir)
	// Put back by hand: not deleted, recorded or not.
	write(t, path, []byte(text))
	if ids := deletedIDs(t, l); len(ids) != 0 {
		t.Fatalf("after putting it back: %v", ids)
	}
	remove(t, path)
	if err := l.Restore("one", deleted(t, l)[0].Version, "owner"); err != nil {
		t.Fatal(err)
	}
	if read(t, path) != text {
		t.Fatal("did not come back as written")
	}
}

func TestDeletedOffersOnlyWhatCanBeRestored(t *testing.T) {
	l, dir := open(t)
	// Never anything that could be restored.
	write(t, filepath.Join(dir, "x.yaml"), []byte("{{{ garbage"))
	save(t, l, sample("One"))
	del(t, l, "x", "owner")
	// Spoilt by hand before it was deleted: the one before that is offered.
	save(t, l, sample("Two"))
	path := filepath.Join(dir, "two.yaml")
	write(t, path, []byte(strings.Replace(read(t, path), "dose: 15", "dose: 99", 1)))
	save(t, l, sample("Three"))
	write(t, path, []byte("{{{ garbage"))
	del(t, l, "two", "owner")
	got := deleted(t, l)
	if len(got) != 1 || got[0].ID != "two" || got[0].Name != "Two" {
		t.Fatalf("Deleted = %+v", got)
	}
	if err := l.Restore("two", got[0].Version, "owner"); err != nil {
		t.Fatal(err)
	}
	if get(t, l, "two").Recipe.DoseG != 15 {
		t.Fatal("restored the spoilt one")
	}
}

// spoilable empties a git object and returns how to put it back.
func spoilable(t *testing.T, dir, hash string) (repair func()) {
	t.Helper()
	path := filepath.Join(dir, ".git", "objects", hash[:2], hash[2:])
	held := []byte(read(t, path))
	spoil(t, dir, hash)
	return func() { write(t, path, held) }
}

// reads returns how many commits Deleted reads, and what it lists.
func reads(t *testing.T, l *Library) (int, []string) {
	t.Helper()
	n := 0
	l.onWalk = func() { n++ }
	defer func() { l.onWalk = nil }()
	ids := deletedIDs(t, l)
	return n, ids
}

func TestDeletedWhenTheLastContentCannotBeRead(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	save(t, l, ground(r, 30))
	content := get(t, l, "one").Revision
	del(t, l, "one", "owner")
	repair := spoilable(t, dir, content)
	log := logged(t)
	for range 2 {
		if got := deleted(t, l); len(got) != 0 {
			t.Fatalf("an older version is offered as the last: %+v", got)
		}
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 {
		t.Fatalf("reported %d times: %q", n, log)
	}
	// Readable again: it is listed, without reading the history once more.
	repair()
	n, ids := reads(t, l)
	if n != 0 || !slices.Equal(ids, []string{"one"}) {
		t.Fatalf("read %d commits, listed %v", n, ids)
	}
	if e, err := l.GetVersion("one", deleted(t, l)[0].Version); err != nil || e.Recipe.Grind != 30 {
		t.Fatalf("GetVersion = %+v, %v", e, err)
	}
}

func TestDeletedWhenAnEarlierContentCannotBeRead(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	content := get(t, l, "one").Revision
	save(t, l, ground(r, 30))
	del(t, l, "one", "owner")
	spoil(t, dir, content)
	got := deleted(t, l)
	if len(got) != 1 {
		t.Fatalf("Deleted = %+v", got)
	}
	if e, err := l.GetVersion("one", got[0].Version); err != nil || e.Recipe.Grind != 30 {
		t.Fatalf("GetVersion = %+v, %v", e, err)
	}
}

// What can be restored despite a lost version that came after it, but could not
// be restored anyway, is offered once that can be told.
func TestDeletedWhenASpoiltVersionCannotBeRead(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	path := filepath.Join(dir, "one.yaml")
	write(t, path, []byte("{{{ garbage"))
	save(t, l, sample("Two"))
	del(t, l, "one", "owner")
	repair := spoilable(t, dir, blobHash([]byte("{{{ garbage")).String())
	if ids := deletedIDs(t, l); len(ids) != 0 {
		t.Fatalf("listed %v", ids)
	}
	repair()
	if got := deleted(t, l); len(got) != 1 || got[0].Name != "One" {
		t.Fatalf("Deleted = %+v", got)
	}
}

func TestDeletedReadsABrokenHistoryOnce(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	del(t, l, "one", "owner")
	deletion := history(t, l, "one")[0].Hash
	save(t, l, sample("Two"))
	save(t, l, sample("Three"))
	del(t, l, "two", "owner")
	repair := spoilable(t, dir, deletion)
	if n, ids := reads(t, l); n == 0 || !slices.Equal(ids, []string{"two"}) {
		t.Fatalf("read %d, listed %v", n, ids)
	}
	if n, ids := reads(t, l); n != 0 || !slices.Equal(ids, []string{"two"}) {
		t.Fatalf("again: read %d, listed %v", n, ids)
	}
	del(t, l, "three", "owner")
	if n, ids := reads(t, l); n != 1 || !slices.Equal(ids, []string{"three", "two"}) {
		t.Fatalf("after a change: read %d, listed %v", n, ids)
	}
	// Now and then the break is tried again.
	repair()
	if n, _ := reads(t, l); n != 0 {
		t.Fatalf("too soon: read %d", n)
	}
	l.seen.broken = l.seen.broken.Add(-2 * brokenAgain)
	if n, ids := reads(t, l); n != 6 || !slices.Equal(ids, []string{"three", "two", "one"}) {
		t.Fatalf("later: read %d, listed %v", n, ids)
	}
}

func TestDeletedWithUnreadableHistory(t *testing.T) {
	l, dir := open(t)
	// What is behind a break cannot be restored, so is not offered.
	save(t, l, sample("One"))
	del(t, l, "one", "owner")
	deletion := history(t, l, "one")[0].Hash
	save(t, l, sample("Two"))
	save(t, l, sample("Three"))
	del(t, l, "two", "owner")
	spoil(t, dir, deletion)
	if ids := deletedIDs(t, l); !slices.Equal(ids, []string{"two"}) {
		t.Fatalf("behind a break: %v", ids)
	}

	write(t, filepath.Join(dir, ".git", "HEAD"), nil)
	if list, err := l.Deleted(); err == nil {
		t.Fatalf("Deleted of a damaged repository = %+v", list)
	}
	if aside, _ := filepath.Glob(filepath.Join(dir, ".git.damaged-*")); len(aside) != 0 {
		t.Fatal("reading moved .git")
	}
	// The next change starts a new history, which holds no deletion.
	save(t, l, sample("Four"))
	if ids := deletedIDs(t, l); len(ids) != 0 {
		t.Fatalf("in a new history: %v", ids)
	}
}

func TestDeletedReadsOnlyWhatIsNew(t *testing.T) {
	l, _ := open(t)
	for range 5 {
		save(t, l, sample("One"))
	}
	del(t, l, "one", "owner")
	looked := 0
	l.onWalk = func() { looked++ }
	if len(deleted(t, l)) != 1 || looked != 6 {
		t.Fatalf("looked at %d commits", looked)
	}
	looked = 0
	if len(deleted(t, l)) != 1 || looked != 0 {
		t.Fatalf("again: looked at %d commits", looked)
	}
	del(t, l, "one-2", "owner")
	save(t, l, sample("Other"))
	looked = 0
	if ids := deletedIDs(t, l); !slices.Equal(ids, []string{"one-2", "one"}) || looked != 2 {
		t.Fatalf("after two changes: %v, looked at %d commits", ids, looked)
	}
}

func TestDeletedWhileOthersChange(t *testing.T) {
	l, dir := open(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			r, err := l.Save(sample("Same"), "owner")
			if err == nil {
				err = l.Delete(r.ID, "owner")
			}
			if err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := l.Deleted(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, d := range deleted(t, l) {
		if _, err := os.Lstat(filepath.Join(dir, d.ID+extension)); err == nil {
			t.Errorf("%s is there", d.ID)
		}
	}
	if len(deleted(t, l)) == 0 {
		t.Error("nothing listed")
	}
}

func BenchmarkDeleted(b *testing.B) {
	l := benchLibrary(b) // 200 commits
	for range 400 {
		r, err := l.Save(sample("Short lived"), "owner")
		if err == nil {
			err = l.Delete(r.ID, "owner")
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.Run("first", func(b *testing.B) {
		for b.Loop() {
			l.seen = trails{}
			if _, err := l.Deleted(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("again", func(b *testing.B) {
		for b.Loop() {
			if _, err := l.Deleted(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
