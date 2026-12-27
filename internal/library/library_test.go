package library

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// TestMain gives the tests a home with a git identity of its own, so that
// nothing of the real user's is read and any leak of a configured one shows.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "library-home-")
	if err != nil {
		panic(err)
	}
	config := "[user]\n\tname = Configured Person\n\temail = configured@example.invalid\n" +
		"[init]\n\tdefaultBranch = configured\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", home)
	// The library warns about what it works around. Tests that care look.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func sample(name string) recipe.Recipe {
	pour := recipe.Pour{VolumeML: 100, TempC: 92, Pattern: recipe.Spiral, FlowRate: 3.2}
	return recipe.Recipe{Name: name, DoseG: 15, Grind: 50, RPM: 90, Pours: []recipe.Pour{pour, pour}}
}

func open(t *testing.T) (*Library, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "recipes")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return l, dir
}

func save(t *testing.T, l *Library, r recipe.Recipe) recipe.Recipe {
	t.Helper()
	saved, err := l.Save(r, "owner")
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func history(t *testing.T, l *Library, id string) []Version {
	t.Helper()
	v, err := l.History(id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// commits returns how many commits the branch holds.
func commits(t *testing.T, dir string) int {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		return 0
	}
	n := 0
	for hash := head.Hash(); ; n++ {
		c, err := repo.CommitObject(hash)
		if err != nil {
			t.Fatal(err)
		}
		if c.Author.Email != c.Committer.Email || !strings.HasSuffix(c.Author.Email, "@pollinator.invalid") ||
			strings.Contains(c.Author.Name, "Configured") || strings.Contains(c.Committer.Name, "Configured") {
			t.Fatalf("commit identity: %v / %v", c.Author, c.Committer)
		}
		if len(c.ParentHashes) == 0 {
			return n + 1
		}
		hash = c.ParentHashes[0]
	}
}

// clean fails unless the repository and its index agree with the files.
func clean(t *testing.T, dir string) {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	status, err := w.Status()
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range status {
		if !strings.HasPrefix(name, ".") && (s.Worktree != git.Unmodified || s.Staging != git.Unmodified) {
			t.Errorf("%s: staging %c, worktree %c", name, s.Staging, s.Worktree)
		}
	}
}

func TestSaveThenGet(t *testing.T) {
	l, dir := open(t)
	want := sample("Morning cup")
	want.Notes = "two lines\nof notes"
	saved := save(t, l, want)
	if saved.ID != "morning-cup" {
		t.Fatalf("ID = %q", saved.ID)
	}
	got, err := l.Get(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParseError != "" || got.Problems != nil || got.Recipe.ID != saved.ID ||
		!bytes.Equal(got.Recipe.YAML(), want.YAML()) {
		t.Fatalf("Get = %+v", got)
	}
	if read(t, filepath.Join(dir, "morning-cup.yaml")) != string(want.YAML()) {
		t.Fatal("file does not hold the recipe")
	}
	if _, err := l.Get("nothing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(nothing) = %v", err)
	}
	clean(t, dir)
}

func TestOpenAgainKeepsRecipes(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(history(t, again, "one")) != 1 {
		t.Fatal("history lost")
	}
}

func TestHistoryIsNewestFirstAndKeepsTheID(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	r.Name = "Renamed"
	renamed, err := l.Save(r, "agent:helper")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.ID != "one" {
		t.Fatalf("ID after rename = %q", renamed.ID)
	}
	save(t, l, sample("Other"))
	v := history(t, l, "one")
	if len(v) != 2 || v[0].Author != "agent:helper" || v[1].Author != "owner" ||
		v[0].Hash == v[1].Hash || v[0].When.IsZero() || v[0].Message != "Update one" || v[1].Message != "Add one" {
		t.Fatalf("History = %+v", v)
	}
	clean(t, dir)
}

func TestUnchangedSaveMakesNoCommit(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	save(t, l, r)
	if n := commits(t, dir); n != 1 {
		t.Fatalf("%d commits", n)
	}
}

func TestSaveUnknownIDIsNotFound(t *testing.T) {
	l, dir := open(t)
	r := sample("Ghost")
	r.ID = "ghost"
	if _, err := l.Save(r, "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Save = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "ghost.yaml")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("file was created")
	}
}

func TestDeleteThenRestore(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	if err := l.Delete(r.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Get(r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete = %v", err)
	}
	if err := l.Delete(r.ID, "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete = %v", err)
	}
	clean(t, dir)
	v := history(t, l, r.ID)
	if len(v) != 1 {
		t.Fatalf("History of a deleted recipe = %+v", v)
	}
	if err := l.Restore(r.ID, v[0].Hash, "agent:helper"); err != nil {
		t.Fatal(err)
	}
	got, err := l.Get(r.ID)
	if err != nil || got.Recipe.Name != "One" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if v = history(t, l, r.ID); len(v) != 2 || v[0].Author != "agent:helper" {
		t.Fatalf("History = %+v", v)
	}
	clean(t, dir)
}

func TestRestoreOlderVersion(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	r.Grind = 30
	save(t, l, r)
	old := history(t, l, r.ID)[1]
	if err := l.Restore(r.ID, old.Hash, "owner"); err != nil {
		t.Fatal(err)
	}
	if got, _ := l.Get(r.ID); got.Recipe.Grind != 50 {
		t.Fatalf("grind = %d", got.Recipe.Grind)
	}
	if n := commits(t, dir); n != 3 {
		t.Fatalf("%d commits", n)
	}
	// Restoring what is already there changes nothing.
	if err := l.Restore(r.ID, old.Hash, "owner"); err != nil {
		t.Fatal(err)
	}
	if n := commits(t, dir); n != 3 {
		t.Fatalf("%d commits after restoring the same", n)
	}
}

func TestRestoreRefusesAHashFromElsewhere(t *testing.T) {
	l, _ := open(t)
	save(t, l, sample("One"))
	save(t, l, sample("Two"))
	other := history(t, l, "two")[0].Hash
	for _, hash := range []string{other, "", "HEAD", other[:7], strings.Repeat("0", 40)} {
		if err := l.Restore("one", hash, "owner"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Restore(%q) = %v", hash, err)
		}
	}
}

func TestRestoreRefusesABadOldVersion(t *testing.T) {
	for name, content := range map[string]string{
		"unparsable": "{{{ not yaml",
		"invalid":    strings.Replace(string(sample("One").YAML()), "dose: 15", "dose: 99", 1),
	} {
		t.Run(name, func(t *testing.T) {
			l, dir := open(t)
			write(t, filepath.Join(dir, "one.yaml"), []byte(content))
			if _, err := l.Save(func() recipe.Recipe { r := sample("One"); r.ID = "one"; return r }(), "owner"); err != nil {
				t.Fatal(err)
			}
			v := history(t, l, "one")
			before := read(t, filepath.Join(dir, "one.yaml"))
			err := l.Restore("one", v[len(v)-1].Hash, "owner")
			if err == nil || !strings.Contains(err.Error(), "cannot be restored") {
				t.Fatalf("Restore = %v", err)
			}
			if read(t, filepath.Join(dir, "one.yaml")) != before {
				t.Fatal("the file changed")
			}
		})
	}
}

func TestDuplicateNamesGetDistinctIDs(t *testing.T) {
	l, _ := open(t)
	var ids []string
	for range 3 {
		ids = append(ids, save(t, l, sample("Same")).ID)
	}
	if !slices.Equal(ids, []string{"same", "same-2", "same-3"}) {
		t.Fatalf("IDs = %v", ids)
	}
}

func TestConcurrentUse(t *testing.T) {
	l, dir := open(t)
	const n = 12
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := l.Save(sample("Same"), "owner")
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = r.ID
			if _, err := l.List(); err != nil {
				t.Error(err)
			}
			if _, err := l.History(r.ID); err != nil {
				t.Error(err)
			}
			if i%2 == 0 {
				if err := l.Delete(r.ID, "agent:x"); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	entries, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	// An ID may be used again once deleted, never while its recipe is there.
	var kept []string
	for i := 1; i < n; i += 2 {
		kept = append(kept, ids[i])
	}
	slices.Sort(kept)
	if len(slices.Compact(kept)) != n/2 || len(entries) != n/2 {
		t.Fatalf("kept %v, %d entries", kept, len(entries))
	}
	clean(t, dir)
}

func TestSlugs(t *testing.T) {
	for name, want := range map[string]string{
		"Morning Cup":                "morning-cup",
		"  --Ethiopia #2 (washed)--": "ethiopia-2-washed",
		"../../etc/passwd":           "etc-passwd",
		"コーヒー":                       "recipe",
		"!!!":                        "recipe",
		strings.Repeat("a ", 200):    strings.TrimSuffix(strings.Repeat("a-", 28), "-"),
	} {
		l, _ := open(t)
		got := save(t, l, sample(name)).ID
		if got != want {
			t.Errorf("slug(%q) = %q, want %q", name, got, want)
		}
		if second := save(t, l, sample(name)).ID; second != want+"-2" || !validID(second) {
			t.Errorf("second slug(%q) = %q", name, second)
		}
	}
}

func TestBadIDsAreRejected(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	outside := filepath.Join(filepath.Dir(dir), "secret.yaml")
	write(t, outside, sample("Secret").YAML())
	for _, id := range []string{"", ".", "..", "../secret", "a/b", `a\b`, "/etc/passwd", ".git", "One", "-a", "a b", "a\x00b", "a.yaml", strings.Repeat("a", 65)} {
		r := sample("x")
		r.ID = id
		if id != "" {
			if _, err := l.Save(r, "owner"); !errors.Is(err, ErrBadID) {
				t.Errorf("Save(%q) = %v", id, err)
			}
		}
		if _, err := l.Get(id); !errors.Is(err, ErrBadID) {
			t.Errorf("Get(%q) = %v", id, err)
		}
		if err := l.Delete(id, "owner"); !errors.Is(err, ErrBadID) {
			t.Errorf("Delete(%q) = %v", id, err)
		}
		if _, err := l.History(id); !errors.Is(err, ErrBadID) {
			t.Errorf("History(%q) = %v", id, err)
		}
		if err := l.Restore(id, "abc", "owner"); !errors.Is(err, ErrBadID) {
			t.Errorf("Restore(%q) = %v", id, err)
		}
	}
	if _, err := l.History("never"); !errors.Is(err, ErrNotFound) {
		t.Errorf("History(never) = %v", err)
	}
}

func TestInvalidRecipeIsRefused(t *testing.T) {
	l, dir := open(t)
	r := sample("One")
	r.DoseG = 99
	_, err := l.Save(r, "owner")
	var invalid *recipe.InvalidError
	if !errors.As(err, &invalid) || len(invalid.Problems) == 0 {
		t.Fatalf("Save = %v", err)
	}
	if entries, _ := l.List(); len(entries) != 0 || commits(t, dir) != 0 {
		t.Fatal("something was written")
	}
}

func TestBadFileDoesNotBreakList(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("beta"))
	save(t, l, sample("Alpha"))
	write(t, filepath.Join(dir, "x.yaml"), []byte("{{{ garbage"))
	write(t, filepath.Join(dir, "invalid.yaml"), []byte(strings.Replace(string(sample("Gamma").YAML()), "dose: 15", "dose: 99", 1)))
	entries, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.Recipe.ID)
	}
	if !slices.Equal(ids, []string{"alpha", "beta", "invalid", "x"}) {
		t.Fatalf("order = %v", ids)
	}
	if entries[3].ParseError == "" || len(entries[2].Problems) == 0 || entries[2].ParseError != "" {
		t.Fatalf("entries = %+v", entries)
	}
	if e, err := l.Get("x"); err != nil || e.ParseError == "" || e.Recipe.ID != "x" {
		t.Fatalf("Get(x) = %+v, %v", e, err)
	}
	if err := l.Delete("x", "owner"); err != nil {
		t.Fatal(err)
	}
	// What was deleted is still in history, though it cannot be restored.
	if v := history(t, l, "x"); len(v) != 1 {
		t.Fatalf("History = %+v", v)
	}
}

func TestFilesThatAreNotRecipesAreIgnored(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	outside := filepath.Join(filepath.Dir(dir), "secret.yaml")
	write(t, outside, sample("Secret").YAML())
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, ".hidden.yaml"), sample("Hidden").YAML())
	write(t, filepath.Join(dir, ".tmp-123"), sample("Temp").YAML())
	write(t, filepath.Join(dir, "one.yaml~"), sample("Backup").YAML())
	write(t, filepath.Join(dir, "Upper Case.yaml"), sample("Upper").YAML())
	if err := os.Mkdir(filepath.Join(dir, "sub.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := l.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("List = %+v, %v", entries, err)
	}
	for _, id := range []string{"link", "sub"} {
		if _, err := l.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%s) = %v", id, err)
		}
		if err := l.Delete(id, "owner"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Delete(%s) = %v", id, err)
		}
		r := sample("x")
		r.ID = id
		if _, err := l.Save(r, "owner"); !errors.Is(err, ErrNotFound) {
			t.Errorf("Save(%s) = %v", id, err)
		}
	}
	if id := save(t, l, sample("Link")).ID; id != "link-2" {
		t.Errorf("new ID over a symlink = %q", id)
	}
	if read(t, outside) != string(sample("Secret").YAML()) {
		t.Fatal("the link's target changed")
	}
}

func TestRestoreDoesNotWriteThroughASymlink(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	v := history(t, l, "one")
	outside := filepath.Join(filepath.Dir(dir), "secret")
	write(t, outside, []byte("keep"))
	path := filepath.Join(dir, "one.yaml")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if err := l.Restore("one", v[0].Hash, "owner"); err == nil {
		t.Fatal("restored over a symlink")
	}
	if read(t, outside) != "keep" {
		t.Fatal("the link's target changed")
	}
}

func TestOutsideEditIsCommittedFirst(t *testing.T) {
	edited := sample("Edited by hand")
	text := append([]byte("# my comment\n"), edited.YAML()...)
	operations := map[string]func(l *Library, oldest string) error{
		"save": func(l *Library, _ string) error {
			r := sample("From the app")
			r.ID = "one"
			_, err := l.Save(r, "agent:helper")
			return err
		},
		"delete":  func(l *Library, _ string) error { return l.Delete("one", "agent:helper") },
		"restore": func(l *Library, oldest string) error { return l.Restore("one", oldest, "agent:helper") },
	}
	for name, operation := range operations {
		for _, how := range []string{"edited", "added"} {
			t.Run(name+" "+how, func(t *testing.T) {
				l, dir := open(t)
				path := filepath.Join(dir, "one.yaml")
				oldest := ""
				if how == "edited" || name == "restore" {
					save(t, l, sample("One"))
					oldest = history(t, l, "one")[0].Hash
				}
				if how == "added" && name == "restore" {
					// Deleted in the app, then a new file put there by hand.
					if err := l.Delete("one", "owner"); err != nil {
						t.Fatal(err)
					}
				}
				write(t, path, text)
				if err := operation(l, oldest); err != nil {
					t.Fatal(err)
				}
				v := history(t, l, "one")
				outside := v[0]
				if name != "delete" {
					outside = v[1]
					if v[0].Author != "agent:helper" {
						t.Errorf("own commit = %+v", v[0])
					}
				}
				if outside.Author != "owner" || !strings.Contains(outside.Message, "outside the app") {
					t.Fatalf("outside commit = %+v", outside)
				}
				// The hand-written version comes back byte for byte.
				if err := l.Restore("one", outside.Hash, "owner"); err != nil {
					t.Fatal(err)
				}
				if read(t, path) != string(text) {
					t.Fatal("hand edit was not kept as written")
				}
				clean(t, dir)
			})
		}
	}
}

func TestSaveOfTheSameRecipeKeepsAHandWrittenFile(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	path := filepath.Join(dir, "one.yaml")
	text := append([]byte("# my comment\n"), r.YAML()...)
	write(t, path, text)
	save(t, l, r)
	if read(t, path) != string(text) {
		t.Fatal("comment lost")
	}
	if n := commits(t, dir); n != 2 {
		t.Fatalf("%d commits: the hand edit should be recorded, nothing else", n)
	}
}

func TestDamagedGit(t *testing.T) {
	damage := map[string]func(t *testing.T, gitDir string){
		"empty HEAD": func(t *testing.T, g string) { write(t, filepath.Join(g, "HEAD"), nil) },
		"empty ref":  func(t *testing.T, g string) { write(t, filepath.Join(g, "refs", "heads", "main"), nil) },
		"lost ref": func(t *testing.T, g string) {
			if err := os.Remove(filepath.Join(g, "refs", "heads", "main")); err != nil {
				t.Fatal(err)
			}
		},
		"zeroed config": func(t *testing.T, g string) { write(t, filepath.Join(g, "config"), make([]byte, 100)) },
		"empty objects": func(t *testing.T, g string) {
			err := filepath.WalkDir(filepath.Join(g, "objects"), func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				if err := os.Chmod(path, 0o644); err != nil {
					return err
				}
				return os.Truncate(path, 0)
			})
			if err != nil {
				t.Fatal(err)
			}
		},
		"emptied": func(t *testing.T, g string) {
			entries, err := os.ReadDir(g)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != "objects" {
					if err := os.RemoveAll(filepath.Join(g, e.Name())); err != nil {
						t.Fatal(err)
					}
				}
			}
		},
	}
	for name, harm := range damage {
		t.Run(name, func(t *testing.T) {
			l, dir := open(t)
			save(t, l, sample("One"))
			save(t, l, sample("Two"))
			harm(t, filepath.Join(dir, ".git"))

			l, err := Open(dir)
			if err != nil {
				t.Fatalf("Open = %v", err)
			}
			if entries, err := l.List(); err != nil || len(entries) != 2 {
				t.Fatalf("List = %+v, %v", entries, err)
			}
			if aside, _ := filepath.Glob(filepath.Join(dir, ".git.damaged-*")); len(aside) != 0 {
				t.Fatal("reading moved .git")
			}
			if _, err := l.History("one"); err == nil {
				t.Fatal("History of a damaged repository gave no error")
			}

			r := sample("One changed")
			r.ID = "one"
			save(t, l, r)
			aside, _ := filepath.Glob(filepath.Join(dir, ".git.damaged-*"))
			if len(aside) != 1 {
				t.Fatalf("moved aside: %v", aside)
			}
			if entries, _ := os.ReadDir(filepath.Join(aside[0], "objects")); len(entries) == 0 {
				t.Fatal("the old objects are gone")
			}
			// The new history starts from the files as they were.
			if v := history(t, l, "one"); len(v) != 2 {
				t.Fatalf("History = %+v", v)
			}
			if v := history(t, l, "two"); len(v) != 1 {
				t.Fatalf("History = %+v", v)
			}
			clean(t, dir)
		})
	}
}

func TestDamagedOldHistoryGivesWhatCanBeRead(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	first := history(t, l, "one")[0].Hash
	r.Grind = 30
	save(t, l, r)
	path := filepath.Join(dir, ".git", "objects", first[:2], first[2:])
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, path, nil)
	if v := history(t, l, "one"); len(v) != 1 {
		t.Fatalf("History = %+v", v)
	}
}

// A power cut can leave an object half made under the name a later save needs.
func TestHalfMadeObjectIsRewritten(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	r := sample("Two")
	hash := blobHash(r.YAML()).String()
	path := filepath.Join(dir, ".git", "objects", hash[:2], hash[2:])
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, path, nil)
	save(t, l, r)
	if err := l.Delete("two", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := l.Restore("two", history(t, l, "two")[0].Hash, "owner"); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableRepositoryIsNotMovedAside(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	l, dir := open(t)
	save(t, l, sample("One"))
	ref := filepath.Join(dir, ".git", "refs", "heads", "main")
	if err := os.Chmod(ref, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ref, 0o644)
	if _, err := l.Save(sample("Two"), "owner"); err == nil {
		t.Fatal("saved")
	}
	if aside, _ := filepath.Glob(filepath.Join(dir, ".git.damaged-*")); len(aside) != 0 {
		t.Fatal("a permission problem is not damage")
	}
	if _, err := os.Lstat(filepath.Join(dir, "two.yaml")); err == nil {
		t.Fatal("wrote a recipe without its history")
	}
}

func TestAuthors(t *testing.T) {
	l, dir := open(t)
	hostile := "agent:bad\nname <evil@example.com>\r\x00\x1b[31m\u202e\u2028" + strings.Repeat("é", 300)
	if _, err := l.Save(sample("One"), hostile); err != nil {
		t.Fatal(err)
	}
	got := history(t, l, "one")[0].Author
	if !strings.HasPrefix(got, "agent:badname evil@example.com[31mé") || len([]rune(got)) > len("agent:")+64 ||
		strings.ContainsFunc(got, func(r rune) bool { return r == '<' || r == '>' || !unicode.IsPrint(r) }) {
		t.Fatalf("author = %q", got)
	}
	commits(t, dir) // checks the address

	if _, err := l.Save(sample("Two"), "agent:<>\n"); err != nil {
		t.Fatal(err)
	}
	if got := history(t, l, "two")[0].Author; got != "agent:unknown" {
		t.Fatalf("author = %q", got)
	}
	for _, author := range []string{"", "someone", "Owner", "owner\n"} {
		if _, err := l.Save(sample("Three"), author); err == nil {
			t.Errorf("Save by %q was accepted", author)
		}
		if err := l.Delete("one", author); err == nil {
			t.Errorf("Delete by %q was accepted", author)
		}
		if err := l.Restore("one", history(t, l, "one")[0].Hash, author); err == nil {
			t.Errorf("Restore by %q was accepted", author)
		}
	}
}

// The repository stays one that git itself reads, after the owner has used it.
func TestOwnersOwnCommitIsBuiltOn(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("One"))
	write(t, filepath.Join(dir, "README"), []byte("mine"))
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := repo.Worktree()
	if _, err := w.Add("README"); err != nil {
		t.Fatal(err)
	}
	author := signature("owner")
	if _, err := w.Commit("notes", &git.CommitOptions{Author: &author}); err != nil {
		t.Fatal(err)
	}
	save(t, l, sample("Two"))
	if n := commits(t, dir); n != 3 {
		t.Fatalf("%d commits", n)
	}
	clean(t, dir)
}

// tracked returns what the newest commit holds under name.
func tracked(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File(name)
	if err != nil {
		return "", false
	}
	content, err := f.Contents()
	if err != nil {
		t.Fatal(err)
	}
	return content, true
}

func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &b
}

func named(id, name string) recipe.Recipe {
	r := sample(name)
	r.ID = id
	return r
}

func TestEveryChangeRecordsOutsideEditsToOtherRecipes(t *testing.T) {
	operations := map[string]func(t *testing.T, l *Library){
		"save new":    func(t *testing.T, l *Library) { save(t, l, sample("Fresh")) },
		"save update": func(t *testing.T, l *Library) { save(t, l, named("a", "A changed")) },
		"delete": func(t *testing.T, l *Library) {
			if err := l.Delete("a", "owner"); err != nil {
				t.Fatal(err)
			}
		},
		"restore": func(t *testing.T, l *Library) {
			if err := l.Restore("a", history(t, l, "a")[0].Hash, "owner"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			l, dir := open(t)
			save(t, l, sample("A"))
			save(t, l, sample("C"))
			added := "# mine\n" + string(sample("B").YAML())
			edited := "# edited\n" + string(sample("C").YAML())
			write(t, filepath.Join(dir, "b.yaml"), []byte(added))
			write(t, filepath.Join(dir, "c.yaml"), []byte(edited))
			operation(t, l)
			for file, want := range map[string]string{"b.yaml": added, "c.yaml": edited} {
				if got, _ := tracked(t, dir, file); got != want {
					t.Errorf("%s was not recorded", file)
				}
			}
			if err := os.Remove(filepath.Join(dir, "b.yaml")); err != nil {
				t.Fatal(err)
			}
			save(t, l, sample("Later"))
			if _, ok := tracked(t, dir, "b.yaml"); ok {
				t.Error("the removal of b.yaml was not recorded")
			}
			clean(t, dir)
			v := history(t, l, "b")
			if len(v) != 1 || !strings.Contains(v[0].Message, "outside the app") {
				t.Fatalf("History = %+v", v)
			}
			if err := l.Restore("b", v[0].Hash, "owner"); err != nil {
				t.Fatal(err)
			}
			if read(t, filepath.Join(dir, "b.yaml")) != added {
				t.Fatal("b.yaml did not come back as written")
			}
		})
	}
}

func unreadable(t *testing.T, path string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })
}

func TestUnreadableFileDoesNotBlockChanges(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("A"))
	save(t, l, sample("B"))
	write(t, filepath.Join(dir, "new.yaml"), sample("New").YAML())
	unreadable(t, filepath.Join(dir, "b.yaml"))
	unreadable(t, filepath.Join(dir, "new.yaml"))
	log := logged(t)
	save(t, l, named("a", "A changed"))
	save(t, l, sample("C"))
	if err := l.Delete("a", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, ok := tracked(t, dir, "b.yaml"); !ok {
		t.Fatal("the unreadable recipe was recorded as deleted")
	}
	if !strings.Contains(log.String(), "b.yaml") || strings.Contains(log.String(), "volume") {
		t.Fatalf("log = %q", log)
	}
	// Its own content cannot be recorded, so it must not be written over.
	if _, err := l.Save(named("b", "Over"), "owner"); err == nil {
		t.Error("saved over an unreadable file")
	}
	if err := l.Delete("b", "owner"); err == nil {
		t.Error("deleted an unreadable file")
	}
	if err := l.Restore("b", history(t, l, "b")[0].Hash, "owner"); err == nil {
		t.Error("restored over an unreadable file")
	}
}

func TestEditMadeDuringAChangeIsRecorded(t *testing.T) {
	during := "# typed meanwhile\n" + string(sample("Meanwhile").YAML())
	// once writes the file the first time the library is about to change it.
	once := func(t *testing.T, l *Library, path string) {
		done := false
		l.beforeRename = func() {
			if !done {
				done = true
				write(t, path, []byte(during))
			}
		}
	}
	recorded := func(t *testing.T, l *Library, id string) bool {
		for _, v := range history(t, l, id) {
			if err := l.Restore(id, v.Hash, "owner"); err != nil {
				t.Fatal(err)
			}
			if read(t, l.path(id)) == during {
				return true
			}
		}
		return false
	}
	operations := map[string]func(l *Library, oldest string) error{
		"save": func(l *Library, _ string) error {
			_, err := l.Save(named("a", "From the app"), "owner")
			return err
		},
		"delete":  func(l *Library, _ string) error { return l.Delete("a", "owner") },
		"restore": func(l *Library, oldest string) error { return l.Restore("a", oldest, "owner") },
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			l, dir := open(t)
			save(t, l, sample("A"))
			oldest := history(t, l, "a")[0].Hash
			save(t, l, named("a", "A newer"))
			once(t, l, filepath.Join(dir, "a.yaml"))
			if err := operation(l, oldest); err != nil {
				t.Fatal(err)
			}
			l.beforeRename = nil
			clean(t, dir)
			if !recorded(t, l, "a") {
				t.Fatal("the edit is lost")
			}
		})
	}
	t.Run("add", func(t *testing.T) {
		l, dir := open(t)
		save(t, l, sample("Other"))
		once(t, l, filepath.Join(dir, "a.yaml"))
		if r := save(t, l, sample("A")); r.ID != "a-2" {
			t.Errorf("ID = %q", r.ID)
		}
		if read(t, filepath.Join(dir, "a.yaml")) != during {
			t.Fatal("the other file was overwritten")
		}
	})
	t.Run("removed", func(t *testing.T) {
		l, dir := open(t)
		save(t, l, sample("A"))
		l.beforeRename = func() { os.Remove(filepath.Join(dir, "a.yaml")) }
		if _, err := l.Save(named("a", "A changed"), "owner"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Save = %v", err)
		}
	})
}

// inHistory reports whether some version of the recipe is exactly content.
func inHistory(t *testing.T, l *Library, dir, id, content string) bool {
	t.Helper()
	repo, err := l.load()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range history(t, l, id) {
		data, err := repo.fileAt(plumbing.NewHash(v.Hash), id+extension)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) == content {
			return true
		}
	}
	return false
}

// changes are the three ways the app writes over or removes a recipe's file.
var changes = map[string]func(l *Library, oldest string) error{
	"save": func(l *Library, _ string) error {
		_, err := l.Save(named("a", "From the app"), "owner")
		return err
	},
	"delete":  func(l *Library, _ string) error { return l.Delete("a", "owner") },
	"restore": func(l *Library, oldest string) error { return l.Restore("a", oldest, "owner") },
}

// twoVersions returns a library with recipe "a" saved twice, its file, and the
// hash of the first version.
func twoVersions(t *testing.T) (l *Library, dir, path, oldest string) {
	t.Helper()
	l, dir = open(t)
	save(t, l, sample("A"))
	oldest = history(t, l, "a")[0].Hash
	save(t, l, named("a", "A newer"))
	return l, dir, filepath.Join(dir, "a.yaml"), oldest
}

func TestEditMadeDuringTheSweepIsRecorded(t *testing.T) {
	during := "# typed meanwhile\n" + string(sample("Meanwhile").YAML())
	for name, operation := range changes {
		t.Run(name, func(t *testing.T) {
			l, dir, path, oldest := twoVersions(t)
			done := false
			l.onSweep = func() func() {
				return func() {
					if !done {
						done = true
						write(t, path, []byte(during))
					}
				}
			}
			if err := operation(l, oldest); err != nil {
				t.Fatal(err)
			}
			if !done || !inHistory(t, l, dir, "a", during) {
				t.Fatal("the edit is lost")
			}
			clean(t, dir)
		})
	}
}

// hidden makes the file unreadable while outside changes are recorded, the
// first times times.
func hidden(t *testing.T, l *Library, path string, times int) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(path, mode); err != nil {
			t.Error(err)
		}
	}
	l.onSweep = func() func() {
		if times == 0 {
			return func() {}
		}
		times--
		chmod(0)
		return func() { chmod(0o644) }
	}
}

func TestFileThatCouldNotBeRecordedIsNotWrittenOver(t *testing.T) {
	edit := "# not yet recorded\n" + string(sample("By hand").YAML())
	for name, operation := range changes {
		t.Run(name+" once", func(t *testing.T) {
			l, dir, path, oldest := twoVersions(t)
			write(t, path, []byte(edit))
			hidden(t, l, path, 1)
			if err := operation(l, oldest); err != nil {
				t.Fatal(err)
			}
			if !inHistory(t, l, dir, "a", edit) {
				t.Fatal("the edit is lost")
			}
			clean(t, dir)
		})
		t.Run(name+" every time", func(t *testing.T) {
			l, _, path, oldest := twoVersions(t)
			write(t, path, []byte(edit))
			hidden(t, l, path, -1)
			err := operation(l, oldest)
			if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatalf("err = %v", err)
			}
			if read(t, path) != edit {
				t.Fatal("the file changed")
			}
		})
	}
}

func TestUnreadableFileIsReportedOnce(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("B"))
	unreadable(t, filepath.Join(dir, "b.yaml"))
	log := logged(t)
	for range 3 {
		save(t, l, sample("A"))
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 {
		t.Fatalf("reported %d times: %q", n, log)
	}
}

func TestOpenWhenHistoryCannotBeCreated(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), sample("A").YAML())
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	log := logged(t)
	l, err := Open(dir)
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	if entries, err := l.List(); err != nil || len(entries) != 1 {
		t.Fatalf("List = %+v, %v", entries, err)
	}
	if log.Len() == 0 {
		t.Error("nothing logged")
	}
	if _, err := l.Save(sample("B"), "owner"); err == nil {
		t.Fatal("saved to a read-only directory")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	save(t, l, sample("B"))
	if len(history(t, l, "a")) != 1 || len(history(t, l, "b")) != 1 {
		t.Fatal("no history once it could be written")
	}
	clean(t, dir)
}

func TestOpenRemovesOnlyItsOwnLeftovers(t *testing.T) {
	_, dir := open(t)
	ours := []string{".library-tmp-123", ".library-git-456"}
	others := []string{".library-tmp-", ".library-tmp-12a", ".tmp-123", "x.library-tmp-1", ".library-tmp-1.bak", ".library-git-7x"}
	for _, name := range append(slices.Clone(ours), others...) {
		if strings.HasPrefix(name, ".library-git-") {
			if err := os.MkdirAll(filepath.Join(dir, name, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		write(t, filepath.Join(dir, name), []byte("x"))
	}
	if _, err := Open(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range ours {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s was left", name)
		}
	}
	for _, name := range others {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was removed", name)
		}
	}
}

func TestHistoryDoesNotHoldUpSaves(t *testing.T) {
	l, _ := open(t)
	save(t, l, sample("A"))
	saved := make(chan error, 1)
	called := false
	l.onWalk = func() {
		called = true
		l.onWalk = nil
		go func() {
			_, err := l.Save(sample("B"), "owner")
			saved <- err
		}()
		select {
		case err := <-saved:
			saved <- err
		case <-time.After(10 * time.Second):
			t.Error("a save waited for History")
		}
	}
	if v := history(t, l, "a"); len(v) != 1 {
		t.Fatalf("History = %+v", v)
	}
	if !called {
		t.Fatal("History looked at no commit")
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
}

func TestHistorySetAsideWhileItIsRead(t *testing.T) {
	l, dir := open(t)
	save(t, l, sample("A"))
	save(t, l, named("a", "A newer"))
	l.onWalk = func() {
		l.onWalk = nil
		write(t, filepath.Join(dir, ".git", "HEAD"), nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, err := l.Save(sample("B"), "owner"); err != nil {
				t.Error(err)
			}
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("a save waited for History")
		}
	}
	if v, err := l.History("a"); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("History = %+v, %v", v, err)
	}
}

func TestIgnoredFileNameIsReportedOnce(t *testing.T) {
	l, dir := open(t)
	write(t, filepath.Join(dir, "Morning Cup.yaml"), sample("Morning Cup").YAML())
	log := logged(t)
	for range 3 {
		if _, err := l.List(); err != nil {
			t.Fatal(err)
		}
	}
	save(t, l, sample("A"))
	if n := strings.Count(log.String(), "Morning Cup.yaml"); n != 1 || strings.Contains(log.String(), "volume") {
		t.Fatalf("reported %d times: %q", n, log)
	}
}

func BenchmarkList200(b *testing.B) {
	l := benchLibrary(b)
	for b.Loop() {
		if _, err := l.List(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSave200(b *testing.B) {
	l := benchLibrary(b)
	r := sample("Recipe 7")
	r.ID = "recipe-7"
	for i := 0; b.Loop(); i++ {
		r.Grind = 1 + i%80
		if _, err := l.Save(r, "owner"); err != nil {
			b.Fatal(err)
		}
	}
}

func benchLibrary(b *testing.B) *Library {
	l, err := Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	for range 200 {
		if _, err := l.Save(sample("Recipe"), "owner"); err != nil {
			b.Fatal(err)
		}
	}
	return l
}
