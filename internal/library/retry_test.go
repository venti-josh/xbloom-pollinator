package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stuck stops the branch from being moved, as a full or failing card does, and
// returns how to let it move again.
func stuck(t *testing.T, dir string) (free func()) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	heads := filepath.Join(dir, ".git", "refs", "heads")
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(heads, mode); err != nil {
			t.Fatal(err)
		}
	}
	chmod(0o555)
	t.Cleanup(func() { os.Chmod(heads, 0o755) })
	return func() { chmod(0o755) }
}

func TestRetryAfterAFailedCommitRecordsWhatWasSaved(t *testing.T) {
	// Each makes the change that fails, and returns what the file should hold.
	changes := map[string]func(l *Library, oldest, base string) (Entry, error){
		"save": func(l *Library, _, base string) (Entry, error) {
			return l.SaveIf(named("a", "From the app"), base, "agent:helper")
		},
		"restore": func(l *Library, oldest, base string) (Entry, error) {
			return l.RestoreIf("a", oldest, base, "agent:helper")
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			l, dir, path, oldest := twoVersions(t)
			base := get(t, l, "a").Revision
			free := stuck(t, dir)
			if _, err := change(l, oldest, base); err == nil {
				t.Fatal("no error")
			}
			held := read(t, path)
			if _, err := change(l, oldest, base); err == nil {
				t.Fatal("success while the history still cannot be written")
			}
			free()
			e, err := change(l, oldest, base)
			if err != nil || e.Revision != blobHash([]byte(held)).String() {
				t.Fatalf("retry = %+v, %v", e, err)
			}
			if got, _ := tracked(t, dir, "a.yaml"); got != held {
				t.Fatal("success, but the last commit does not hold it")
			}
			n := commits(t, dir)
			if _, err := change(l, oldest, base); err != nil || commits(t, dir) != n {
				t.Fatalf("once more: %v", err)
			}
			write(t, path, []byte(strings.Replace(held, "grind: 50", "grind: 20", 1)+"# by hand\n"))
			save(t, l, sample("Later"))
			if !inHistory(t, l, dir, "a", held) {
				t.Fatal("what was reported saved is gone")
			}
			clean(t, dir)
		})
	}
}

// meanwhile runs change at the first commit the next walk of history reads, and
// fails if it has to wait for that walk.
func meanwhile(t *testing.T, l *Library, change func() error) (ran *bool) {
	t.Helper()
	ran = new(bool)
	l.onWalk = func() {
		l.onWalk = nil
		*ran = true
		done := make(chan error, 1)
		go func() { done <- change() }()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("a save waited for the history to be read")
		}
	}
	return ran
}

func TestRestoreDoesNotHoldUpSaves(t *testing.T) {
	l, dir, _, oldest := twoVersions(t)
	ran := meanwhile(t, l, func() error { _, err := l.Save(sample("B"), "owner"); return err })
	if err := l.Restore("a", oldest, "owner"); err != nil || !*ran {
		t.Fatalf("Restore = %v", err)
	}
	clean(t, dir)
}

func TestRestoreComparesWithWhatIsSavedWhileItReads(t *testing.T) {
	l, dir, _, oldest := twoVersions(t)
	base := get(t, l, "a").Revision
	meanwhile(t, l, func() error { _, err := l.Save(named("a", "Meanwhile"), "owner"); return err })
	_, err := l.RestoreIf("a", oldest, base, "owner")
	conflict(t, err, get(t, l, "a").Revision)
	if get(t, l, "a").Recipe.Name != "Meanwhile" {
		t.Fatal("written over")
	}
	clean(t, dir)
}

func TestRestoreFromHistorySetAsideWhileItIsRead(t *testing.T) {
	l, dir, path, oldest := twoVersions(t)
	before := read(t, path)
	meanwhile(t, l, func() error {
		write(t, filepath.Join(dir, ".git", "HEAD"), nil)
		_, err := l.Save(sample("B"), "owner")
		return err
	})
	if err := l.Restore("a", oldest, "owner"); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("Restore = %v", err)
	}
	if read(t, path) != before {
		t.Fatal("the file changed")
	}
}
