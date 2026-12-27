package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// spoil empties a git object, as a failing card might.
func spoil(t *testing.T, dir, hash string) {
	t.Helper()
	path := filepath.Join(dir, ".git", "objects", hash[:2], hash[2:])
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, path, nil)
}

func TestGetVersion(t *testing.T) {
	l, dir := open(t)
	r := save(t, l, sample("One"))
	first := get(t, l, "one")
	save(t, l, ground(r, 30))
	old := history(t, l, "one")[1].Hash

	e, err := l.GetVersion("one", old)
	if err != nil || e.Recipe.ID != "one" || e.Recipe.Grind != 50 || e.Revision != first.Revision || e.ParseError != "" || e.Problems != nil {
		t.Fatalf("GetVersion = %+v, %v", e, err)
	}
	if get(t, l, "one").Recipe.Grind != 30 || commits(t, dir) != 2 {
		t.Fatal("looking changed something")
	}
	// Of a deleted recipe too.
	if err := l.Delete("one", "owner"); err != nil {
		t.Fatal(err)
	}
	if e, err := l.GetVersion("one", old); err != nil || e.Recipe.Grind != 50 {
		t.Fatalf("after a delete: %+v, %v", e, err)
	}
}

func TestGetVersionOfWhatDoesNotParse(t *testing.T) {
	l, dir := open(t)
	write(t, filepath.Join(dir, "x.yaml"), []byte("{{{ garbage"))
	save(t, l, sample("One"))
	e, err := l.GetVersion("x", history(t, l, "x")[0].Hash)
	if err != nil || e.ParseError == "" || e.Recipe.ID != "x" {
		t.Fatalf("GetVersion = %+v, %v", e, err)
	}
}

func TestGetVersionServesOnlyThatRecipesVersions(t *testing.T) {
	l, _ := open(t)
	save(t, l, sample("One"))
	save(t, l, sample("Two"))
	own := history(t, l, "one")[0].Hash
	other := history(t, l, "two")[0].Hash
	blob := get(t, l, "one").Revision
	for _, hash := range []string{other, blob, "", "HEAD", "main", own[:7], strings.ToUpper(own), own + "0",
		strings.Repeat("0", 40), "../../secret", "a\x00b", strings.Repeat("f", 4000)} {
		if e, err := l.GetVersion("one", hash); !errors.Is(err, ErrNotFound) || e.Revision != "" {
			t.Errorf("GetVersion(%q) = %+v, %v", hash, e, err)
		}
	}
	for _, id := range []string{"", "..", "../secret", "a/b", "One", ".git"} {
		if _, err := l.GetVersion(id, own); !errors.Is(err, ErrBadID) {
			t.Errorf("GetVersion(%q) = %v", id, err)
		}
	}
	if _, err := l.GetVersion("never", own); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetVersion(never) = %v", err)
	}
}

func TestGetVersionThatCannotBeRead(t *testing.T) {
	// three versions, and what to spoil of the second.
	for _, what := range []string{"content", "commit"} {
		t.Run(what, func(t *testing.T) {
			l, dir := open(t)
			r := save(t, l, sample("One"))
			oldest := history(t, l, "one")[0].Hash
			save(t, l, ground(r, 30))
			middle := get(t, l, "one").Revision
			second := history(t, l, "one")[0].Hash
			save(t, l, ground(r, 40))
			hashes := []string{second}
			if what == "content" {
				spoil(t, dir, middle)
			} else {
				spoil(t, dir, second)
				hashes = append(hashes, oldest) // behind the break: nobody can tell
			}
			for _, hash := range hashes {
				e, err := l.GetVersion("one", hash)
				if !errors.Is(err, ErrUnreadableVersion) || errors.Is(err, ErrNotFound) || e.Revision != "" {
					t.Fatalf("GetVersion = %+v, %v", e, err)
				}
			}
			err := l.Restore("one", second, "owner")
			if err == nil {
				t.Fatal("restored it")
			}
			_, errIf := l.RestoreIf("one", second, get(t, l, "one").Revision, "owner")
			// Where only the content is gone, it is still known to be a version.
			if what == "content" && !(errors.Is(err, ErrUnreadableVersion) && errors.Is(errIf, ErrUnreadableVersion)) {
				t.Fatalf("Restore = %v, RestoreIf = %v", err, errIf)
			}
		})
	}
	t.Run("repository", func(t *testing.T) {
		l, dir := open(t)
		save(t, l, sample("One"))
		hash := history(t, l, "one")[0].Hash
		write(t, filepath.Join(dir, ".git", "HEAD"), nil)
		if _, err := l.GetVersion("one", hash); !errors.Is(err, ErrUnreadableVersion) {
			t.Fatalf("GetVersion = %v", err)
		}
		if aside, _ := filepath.Glob(filepath.Join(dir, ".git.damaged-*")); len(aside) != 0 {
			t.Fatal("reading moved .git")
		}
	})
}
