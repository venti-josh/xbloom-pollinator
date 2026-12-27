// Package library keeps the recipes as YAML files, one for each, in a directory
// that is also a git repository, so that no version is lost.
//
// The files are the truth and history is a record of them: List and Get never
// touch the repository. It is written for a computer whose power can be cut at
// any moment. A file is replaced by renaming a synced copy over it, and a
// commit's objects are synced before the branch is moved to it, the same way.
// The library therefore makes its commits itself rather than through go-git's
// worktree, which syncs nothing and rewrites references in place. It reads no
// git configuration but the repository's own.
//
// Files may also be written and removed by hand. Every change first records, in
// one commit, whatever in the directory differs from the last one.
//
// If the repository is damaged all the same, reading recipes still works and
// History says what is wrong. The next change renames .git to
// .git.damaged-<date>-<time>, never deleting it, and starts a new repository
// from the files as they are.
//
// What it works around it reports to slog.Default, never with a file's content.
package library

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

var (
	// ErrNotFound is returned for a recipe, or a version of one, that is not
	// there.
	ErrNotFound = errors.New("recipe not found")
	// ErrBadID is returned for text that cannot be a recipe's ID.
	ErrBadID = errors.New("not a recipe ID")
)

// Entry is one recipe file.
type Entry struct {
	Recipe     recipe.Recipe // only the ID is set if the file does not parse
	Problems   []recipe.FieldError
	ParseError string
	Revision   string // of the file's content, to base a change on
}

// Version is what a recipe held after one commit.
type Version struct {
	Hash    string
	When    time.Time
	Author  string // "owner" or "agent:<client name>"
	Message string
}

// Library is the recipes in one directory. Its methods are safe for concurrent
// use; only one Library should write to a directory.
type Library struct {
	dir string
	mu  sync.Mutex // held to change anything and to load the repository

	generation atomic.Uint32 // counts repositories set aside
	warned     sync.Map      // names of files already warned about
	seen       trails

	// Set by tests, to act while the library is at work.
	beforeRename func()               // just before a recipe's file is replaced or removed
	onWalk       func()               // at each commit History or Deleted reads
	onSweep      func() (done func()) // around recording outside changes
}

const (
	owner       = "owner"
	agentPrefix = "agent:"
	extension   = ".yaml"
	maxID       = 64
	maxSlug     = maxID - 8 // room for "-2" and up
	maxAgent    = 64        // characters of an agent's name

	// What the library makes for a moment in its directory. A power cut can
	// leave one behind.
	tempFile = ".library-tmp-"
	tempGit  = ".library-git-"
	attempts = 3 // at a change, when the file keeps changing underneath it
)

var (
	idPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	leftoverPattern = regexp.MustCompile("^(" + regexp.QuoteMeta(tempFile) + "|" + regexp.QuoteMeta(tempGit) + ")[0-9]+$")
)

// errSetAside is what a reader of the history is told when the repository is
// found damaged and replaced under it.
var errSetAside = errors.New("the history was set aside as damaged while it was being read: try again")

// errChanged says that a file does not hold what history last recorded of it, so
// writing over it could lose something.
var errChanged = errors.New("nothing was changed: the file could not be recorded in history first, because it keeps changing or cannot be read")

func validID(id string) bool { return len(id) <= maxID && idPattern.MatchString(id) }

// Open returns the library in dir, creating the directory and its repository if
// they are missing. A repository that cannot be created, as on a full card, does
// not stop the recipes being read: the next change tries again.
func Open(dir string) (*Library, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("open recipe library: %w", err)
	}
	l := &Library{dir: dir}
	l.removeLeftovers()
	if _, err := os.Lstat(l.gitPath()); errors.Is(err, fs.ErrNotExist) {
		if err := l.initRepository(); err != nil {
			slog.Warn("cannot start the history of the recipes yet", "error", err)
		}
	}
	return l, nil
}

func (l *Library) removeLeftovers() {
	files, err := os.ReadDir(l.dir)
	if err != nil {
		return // List will say
	}
	for _, f := range files {
		found := leftoverPattern.FindStringSubmatch(f.Name())
		if found == nil {
			continue
		}
		path := filepath.Join(l.dir, f.Name())
		switch {
		case found[1] == tempFile && f.Type().IsRegular():
			err = os.Remove(path)
		case found[1] == tempGit && f.IsDir():
			err = os.RemoveAll(path)
		}
		if err != nil {
			slog.Warn("cannot remove a leftover file", "error", err)
		}
	}
}

// List returns every recipe, sorted by name. A file that does not parse is
// listed under its ID.
func (l *Library) List() ([]Entry, error) {
	ids, err := l.ids()
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(ids))
	for _, id := range ids {
		e, err := l.Get(id)
		switch {
		case errors.Is(err, ErrNotFound): // deleted since the directory was read
			continue
		case err != nil:
			e = Entry{Recipe: recipe.Recipe{ID: id}, ParseError: err.Error()}
		}
		entries = append(entries, e)
	}
	key := func(e Entry) string { return strings.ToLower(cmp.Or(e.Recipe.Name, e.Recipe.ID)) }
	slices.SortFunc(entries, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(key(a), key(b)), cmp.Compare(a.Recipe.ID, b.Recipe.ID))
	})
	return entries, nil
}

// Get returns one recipe. A file that does not parse or validate is not an
// error: the Entry says what is wrong with it.
func (l *Library) Get(id string) (Entry, error) {
	if !validID(id) {
		return Entry{}, ErrBadID
	}
	data, err := l.read(id)
	if err != nil {
		return Entry{}, err
	}
	return entryOf(id, data), nil
}

// Save writes r and commits it, and returns it with its ID. Without an ID it is
// a new recipe, named after r.Name. With one it replaces that recipe, or returns
// ErrNotFound if there is none, so that a stale page does not bring back a
// deleted recipe. A recipe the machine cannot take is refused with a
// *recipe.InvalidError.
func (l *Library) Save(r recipe.Recipe, author string) (recipe.Recipe, error) {
	saved, _, err := l.save(r, nil, author)
	return saved, err
}

// save is Save, and SaveIf when there is a base. It returns the recipe given,
// with its ID, and what the file holds afterwards.
func (l *Library) save(r recipe.Recipe, base *string, author string) (recipe.Recipe, Entry, error) {
	none := recipe.Recipe{}
	refuse := func(err error) (recipe.Recipe, Entry, error) { return none, Entry{}, err }
	author, err := cleanAuthor(author)
	if err != nil {
		return refuse(err)
	}
	if r.ID != "" && !validID(r.ID) {
		return refuse(ErrBadID)
	}
	if r.ID == "" && base != nil && *base != "" {
		return refuse(errors.New("a new recipe is based on no version"))
	}
	if problems := r.Validate(); len(problems) > 0 {
		return refuse(&recipe.InvalidError{Problems: problems})
	}
	data := r.YAML()
	// The same recipe: the file is left as it was written, comments and all.
	same := func(current []byte) bool {
		if current == nil {
			return false
		}
		old, err := recipe.Parse(current)
		return err == nil && bytes.Equal(old.YAML(), data)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	id := r.ID
	if id != "" {
		current, err := l.current(id)
		if err != nil {
			return refuse(err)
		}
		// What is there already needs no base. It needs no history either if
		// the last commit holds it. If that does not, as after a commit that
		// failed, success has to wait until it has been recorded.
		unchanged := base != nil && same(current)
		if unchanged && l.recorded(id, current) {
			return r, entryOf(id, current), nil
		}
		if !unchanged {
			if err := checkBase(id, current, base); err != nil {
				return refuse(err)
			}
			if current == nil {
				return refuse(ErrNotFound)
			}
		}
	}
	held := data // by the file afterwards
	err = l.change(func(repo *repository) error {
		var current []byte
		verb := "Update"
		if r.ID == "" {
			verb = "Add"
			if id, err = l.newID(r.Name); err != nil {
				return err
			}
		} else {
			if current, err = l.current(id); err != nil {
				return err
			}
			if same(current) {
				if !repo.holds(id, current) {
					return errChanged
				}
				held = current
				return nil
			}
			if err := checkBase(id, current, base); err != nil {
				return err
			}
			if current == nil {
				return ErrNotFound
			}
		}
		return l.write(repo, id, current, data, verb+" "+id, author)
	})
	if err != nil {
		return refuse(fmt.Errorf("save %s: %w", cmp.Or(id, "a new recipe"), err))
	}
	r.ID = id
	return r, entryOf(id, held), nil
}

// Delete removes a recipe and commits that. Its history stays.
func (l *Library) Delete(id, author string) error {
	return l.delete(id, nil, author)
}

// delete is Delete, and DeleteIf when there is a base.
func (l *Library) delete(id string, base *string, author string) error {
	author, err := cleanAuthor(author)
	if err != nil {
		return err
	}
	if !validID(id) {
		return ErrBadID
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	// there returns what is to be removed.
	there := func() ([]byte, error) {
		current, err := l.current(id)
		if err == nil {
			err = checkBase(id, current, base)
		}
		if err == nil && current == nil {
			err = ErrNotFound
		}
		return current, err
	}
	if _, err := there(); err != nil {
		return err
	}
	err = l.change(func(repo *repository) error {
		current, err := there()
		if err != nil {
			return err
		}
		return l.write(repo, id, current, nil, "Delete "+id, author)
	})
	if err != nil {
		return fmt.Errorf("delete %s: %w", id, err)
	}
	return nil
}

// History returns the versions of a recipe, newest first, whether or not it has
// been deleted since. Every one is something the file held, so deletions are not
// listed. Older versions that can no longer be read are left out.
func (l *Library) History(id string) ([]Version, error) {
	if !validID(id) {
		return nil, ErrBadID
	}
	// The lock is held only to find the newest commit: walking a long history
	// takes a while, and what it reads does not change.
	l.mu.Lock()
	generation := l.generation.Load()
	repo, err := l.loadForHistory(id)
	l.mu.Unlock()
	var versions []Version
	if err == nil {
		versions, _, err = l.walk(repo, id)
	}
	if l.generation.Load() != generation {
		return nil, errSetAside
	}
	return versions, err
}

// Restore makes a version from the recipe's history current again, byte for
// byte, as a new commit.
func (l *Library) Restore(id, hash, author string) error {
	_, err := l.restore(id, hash, nil, author)
	return err
}

// restore is Restore, and RestoreIf when there is a base.
func (l *Library) restore(id, hash string, base *string, author string) (Entry, error) {
	refuse := func(err error) (Entry, error) { return Entry{}, err }
	author, err := cleanAuthor(author)
	if err != nil {
		return refuse(err)
	}
	if !validID(id) {
		return refuse(ErrBadID)
	}

	// As in History, the lock is held only to find the newest commit while the
	// version is looked for: what a version held does not change.
	l.mu.Lock()
	generation := l.generation.Load()
	repo, err := l.loadForHistory(id)
	l.mu.Unlock()
	var data []byte
	if err == nil {
		data, err = l.restorable(repo, id, hash)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.generation.Load() != generation {
		return refuse(errSetAside)
	}
	if err != nil {
		return refuse(err)
	}
	restored := entryOf(id, data)
	// there reports whether the file holds the version already.
	there := func(current []byte) bool { return base != nil && current != nil && bytes.Equal(current, data) }
	if base != nil {
		current, err := l.current(id)
		if err != nil {
			return refuse(err)
		}
		if there(current) && l.recorded(id, current) {
			return restored, nil
		}
		if !there(current) {
			if err := checkBase(id, current, base); err != nil {
				return refuse(err)
			}
		}
	}
	message := "Restore " + id + " to " + hash[:7]
	err = l.change(func(repo *repository) error {
		if info, err := os.Lstat(l.path(id)); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not an ordinary file", id+extension)
		}
		current, err := l.current(id)
		if err != nil {
			return err
		}
		if there(current) {
			if !repo.holds(id, current) {
				return errChanged
			}
			return nil
		}
		if err := checkBase(id, current, base); err != nil {
			return err
		}
		return l.write(repo, id, current, data, message, author)
	})
	if err != nil {
		return refuse(fmt.Errorf("restore %s: %w", id, err))
	}
	return restored, nil
}

// restorable returns what a recipe's file held at a version, if that can be put
// back.
func (l *Library) restorable(repo *repository, id, hash string) ([]byte, error) {
	versions, _, err := l.walk(repo, id)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(versions, func(v Version) bool { return v.Hash == hash }) {
		return nil, fmt.Errorf("%w: %s has no such version", ErrNotFound, id)
	}
	data, err := repo.fileAt(plumbing.NewHash(hash), id+extension)
	if err != nil {
		return nil, fmt.Errorf("restore %s: %w: %w", id, ErrUnreadableVersion, err)
	}
	old, err := recipe.Parse(data)
	if err == nil {
		if problems := old.Validate(); len(problems) > 0 {
			err = &recipe.InvalidError{Problems: problems}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("that version of %s cannot be restored: %w", id, err)
	}
	return data, nil
}

// holds reports whether the newest commit has data as the recipe's file.
func (r *repository) holds(id string, data []byte) bool {
	e, err := r.tree.FindEntry(id + extension)
	return err == nil && e.Hash == blobHash(data)
}

// recorded is holds for the repository as it is, false if it cannot be read.
func (l *Library) recorded(id string, data []byte) bool {
	repo, err := l.load()
	return err == nil && repo.holds(id, data)
}

// change readies the repository and runs op. If the file it is changing turns
// out not to be recorded, it records it and runs op again, a few times at most.
func (l *Library) change(op func(*repository) error) error {
	repo, err := l.ready()
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		if err := op(repo); !errors.Is(err, errChanged) || attempt == attempts {
			return err
		}
		if err := l.sweep(repo); err != nil {
			return err
		}
	}
}

// write commits a recipe and puts data in its file, or removes the file if data
// is nil. current is what the caller read in the file, nil if there was none.
// Nothing is changed, and the answer is errChanged, if the file holds something
// else by now, or anything that the last commit does not.
func (l *Library) write(repo *repository, id string, current, data []byte, message, author string) error {
	return l.commit(repo, map[string][]byte{id + extension: data}, message, author, func() error {
		if l.beforeRename != nil {
			l.beforeRename()
		}
		now, err := l.current(id)
		if err != nil {
			return err
		}
		if (now == nil) != (current == nil) || !bytes.Equal(now, current) {
			return errChanged
		}
		// repo is still at the commit before this one. What the caller read may
		// itself be newer than what was recorded.
		if now != nil && !repo.holds(id, now) {
			return errChanged
		}
		if data != nil {
			return l.replace(l.path(id), data)
		}
		if err := os.Remove(l.path(id)); err != nil {
			return err
		}
		return syncPath(l.dir)
	})
}

// current returns what a recipe's file holds, nil if there is none.
func (l *Library) current(id string) ([]byte, error) {
	data, err := l.read(id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return data, err
}

// cleanAuthor checks who is changing something. An agent gives its own name, so
// only printable characters that cannot end it early are kept.
func cleanAuthor(author string) (string, error) {
	if author == owner {
		return author, nil
	}
	name, ok := strings.CutPrefix(author, agentPrefix)
	if !ok {
		return "", fmt.Errorf("author must be %q or %q and a name", owner, agentPrefix)
	}
	kept := []rune(strings.Map(func(r rune) rune {
		if r == '<' || r == '>' || r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name))
	name = strings.TrimSpace(string(kept[:min(len(kept), maxAgent)]))
	return agentPrefix + cmp.Or(name, "unknown"), nil
}

// signature is the author of a commit. The address can belong to nobody.
func signature(author string) object.Signature {
	kind, _, _ := strings.Cut(author, ":")
	return object.Signature{Name: author, Email: kind + "@pollinator.invalid", When: time.Now()}
}

func slug(name string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(name) {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			gap = b.Len() > 0
			continue
		}
		if gap {
			b.WriteByte('-')
			gap = false
		}
		b.WriteRune(r)
	}
	s := b.String()
	return cmp.Or(strings.TrimRight(s[:min(len(s), maxSlug)], "-"), "recipe")
}

// newID returns a slug of name that nothing in the directory has.
func (l *Library) newID(name string) (string, error) {
	base := slug(name)
	id := base
	for n := 2; ; n++ {
		_, err := os.Lstat(l.path(id))
		if errors.Is(err, fs.ErrNotExist) {
			return id, nil
		}
		if err != nil {
			return "", err
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
}

func (l *Library) path(id string) string { return filepath.Join(l.dir, id+extension) }

func (l *Library) gitPath(elem ...string) string {
	return filepath.Join(append([]string{l.dir, ".git"}, elem...)...)
}

// ids returns the recipes present: ordinary files named <id>.yaml.
func (l *Library) ids() ([]string, error) {
	files, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, fmt.Errorf("read recipe library: %w", err)
	}
	var ids []string
	for _, f := range files {
		name := f.Name()
		if id, ok := strings.CutSuffix(name, extension); ok && validID(id) {
			if f.Type().IsRegular() {
				ids = append(ids, id)
			}
			continue
		}
		// Somebody may be waiting for this one to appear.
		kind := strings.ToLower(filepath.Ext(name))
		if f.Type().IsRegular() && !strings.HasPrefix(name, ".") && (kind == extension || kind == ".yml") {
			if _, told := l.warned.LoadOrStore(name, true); !told {
				slog.Warn("ignoring a file: a recipe's name is lower-case letters, digits and hyphens, ending .yaml", "file", name)
			}
		}
	}
	return ids, nil
}

// read returns a recipe's file. Anything but an ordinary file is no recipe.
func (l *Library) read(id string) ([]byte, error) {
	info, err := os.Lstat(l.path(id))
	if err == nil && !info.Mode().IsRegular() {
		return nil, ErrNotFound
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(l.path(id))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return data, err
}

// replace puts data in the file at path, whole or not at all. The temporary file
// is made in the library's directory, where a leftover is ignored.
func (l *Library) replace(path string, data []byte) error {
	f, err := os.CreateTemp(l.dir, tempFile+"*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing to remove once renamed
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

// syncPath flushes a file or a directory to the disk.
func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// repository is the git repository as it was when opened. head is nil before the
// first commit.
type repository struct {
	*git.Repository
	head *object.Commit
	tree *object.Tree // head's
}

// load opens the repository and reads its newest commit.
func (l *Library) load() (*repository, error) {
	r, err := git.PlainOpen(l.dir)
	if err != nil {
		return nil, err
	}
	ref, err := r.Reference(plumbing.HEAD, true)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		// No commit yet, unless there are objects: then the branch was lost.
		if found, err := filepath.Glob(l.gitPath("objects", "??*", "*")); err != nil || len(found) > 0 {
			return nil, cmp.Or(err, errors.New("the branch is missing"))
		}
		return &repository{Repository: r, tree: &object.Tree{}}, nil
	}
	if err != nil {
		return nil, err
	}
	head, err := r.CommitObject(ref.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := head.Tree()
	if err != nil {
		return nil, err
	}
	return &repository{Repository: r, head: head, tree: tree}, nil
}

// refused returns the system's refusal to read part of .git, if there is one.
// Such a thing may pass, and is no reason to think the repository damaged. cause
// is what go-git said, which hides most refusals behind "not found".
func (l *Library) refused(cause error) error {
	var errno syscall.Errno
	if errors.As(cause, &errno) && errno != syscall.ENOENT {
		return cause
	}
	err := filepath.WalkDir(l.gitPath(), func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		return f.Close()
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ready returns a repository that can be committed to and that holds the files
// as they are. A damaged one is moved aside and a new one started.
func (l *Library) ready() (*repository, error) {
	repo, err := l.load()
	if err != nil {
		if refusal := l.refused(err); refusal != nil {
			return nil, fmt.Errorf("read recipe history: %w", refusal)
		}
		if err := l.moveAside(err); err != nil {
			return nil, fmt.Errorf("set aside damaged recipe history: %w", err)
		}
		if err := l.initRepository(); err != nil {
			return nil, fmt.Errorf("start recipe history: %w", err)
		}
		if repo, err = l.load(); err != nil {
			return nil, fmt.Errorf("start recipe history: %w", err)
		}
	}
	if err := l.sweep(repo); err != nil {
		return nil, err
	}
	return repo, nil
}

// sweep records in one commit every recipe file that was written or removed
// outside the app. A file that cannot be read is left as last recorded.
func (l *Library) sweep(repo *repository) error {
	if l.onSweep != nil {
		defer l.onSweep()()
	}
	ids, err := l.ids()
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for _, id := range ids {
		data, err := l.read(id)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				if _, told := l.warned.LoadOrStore(id+extension, true); !told {
					slog.Warn("cannot record a recipe file in history", "error", err)
				}
			}
			continue
		}
		name := id + extension
		if e, err := repo.tree.FindEntry(name); err != nil || e.Hash != blobHash(data) {
			files[name] = data
		}
	}
	for _, e := range repo.tree.Entries {
		id, ok := strings.CutSuffix(e.Name, extension)
		if !ok || !validID(id) || e.Mode == filemode.Dir {
			continue
		}
		if _, err := os.Lstat(l.path(id)); errors.Is(err, fs.ErrNotExist) {
			files[e.Name] = nil
		}
	}
	if len(files) == 0 {
		return nil
	}
	if err := l.commit(repo, files, "Record changes made outside the app", owner, nil); err != nil {
		return fmt.Errorf("record changes made outside the app: %w", err)
	}
	return nil
}

// moveAside renames .git, if there is one.
func (l *Library) moveAside(cause error) error {
	if _, err := os.Lstat(l.gitPath()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	base := l.gitPath() + ".damaged-" + time.Now().Format("20060102-150405")
	// The clock of a computer without a battery can repeat itself.
	aside := base
	for n := 2; ; n++ {
		if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
			break
		}
		aside = fmt.Sprintf("%s-%d", base, n)
	}
	slog.Warn("recipe history is damaged: moving it aside and starting a new one", "to", aside, "error", cause)
	l.generation.Add(1) // first, so that a reader that fails knows why
	if err := os.Rename(l.gitPath(), aside); err != nil {
		return err
	}
	return syncPath(l.dir)
}

// initRepository makes the repository elsewhere and moves it into place, so
// that there is never half of one.
func (l *Library) initRepository() error {
	temp, err := os.MkdirTemp(l.dir, tempGit+"*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	_, err = git.PlainInitWithOptions(temp, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	})
	if err != nil {
		return err
	}
	made := filepath.Join(temp, ".git")
	err = filepath.WalkDir(made, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return syncPath(path)
	})
	if err != nil {
		return err
	}
	if err := os.Rename(made, l.gitPath()); err != nil {
		return err
	}
	return syncPath(l.dir)
}

// commit records files (a nil one is removed) on top of repo's newest commit,
// and moves repo on to it. apply, if not nil, brings the directory in line: it
// runs once everything but the branch has been written, so that a full disk is
// found out before the file changes. If nothing differs there is no commit.
func (l *Library) commit(repo *repository, files map[string][]byte, message, author string, apply func() error) error {
	entries := slices.DeleteFunc(slices.Clone(repo.tree.Entries), func(e object.TreeEntry) bool {
		_, changing := files[e.Name]
		return changing
	})
	for name, data := range files {
		if data == nil {
			continue
		}
		hash := blobHash(data)
		if old, err := repo.tree.FindEntry(name); err != nil || old.Hash != hash {
			blob := repo.Storer.NewEncodedObject()
			blob.SetType(plumbing.BlobObject)
			w, err := blob.Writer()
			if err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
			if _, err := l.store(repo, blob); err != nil {
				return err
			}
		}
		entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Regular, Hash: hash})
	}
	slices.SortFunc(entries, func(a, b object.TreeEntry) int {
		// Git sorts a directory as though its name ended in "/".
		key := func(e object.TreeEntry) string {
			if e.Mode == filemode.Dir {
				return e.Name + "/"
			}
			return e.Name
		}
		return cmp.Compare(key(a), key(b))
	})

	treeObject := repo.Storer.NewEncodedObject()
	if err := (&object.Tree{Entries: entries}).Encode(treeObject); err != nil {
		return err
	}
	unchanged := repo.head == nil && len(entries) == 0 || repo.head != nil && repo.head.TreeHash == treeObject.Hash()
	if unchanged {
		if apply == nil {
			return nil
		}
		return apply()
	}
	treeHash, err := l.store(repo, treeObject)
	if err != nil {
		return err
	}
	who := signature(author)
	commit := &object.Commit{Author: who, Committer: who, Message: message, TreeHash: treeHash}
	if repo.head != nil {
		commit.ParentHashes = []plumbing.Hash{repo.head.Hash}
	}
	commitObject := repo.Storer.NewEncodedObject()
	if err := commit.Encode(commitObject); err != nil {
		return err
	}
	hash, err := l.store(repo, commitObject)
	if err != nil {
		return err
	}
	if apply != nil {
		if err := apply(); err != nil {
			return err
		}
	}
	if err := l.moveBranch(repo, hash); err != nil {
		return err
	}
	if repo.head, err = repo.CommitObject(hash); err != nil {
		return err
	}
	if repo.tree, err = repo.head.Tree(); err != nil {
		return err
	}
	// Only git's own commands read the index; the commit stands without it.
	if err := l.writeIndex(repo.tree); err != nil {
		slog.Warn("could not update the git index of the recipe library", "error", err)
	}
	return nil
}

// store writes a git object and syncs it.
func (l *Library) store(repo *repository, o plumbing.EncodedObject) (plumbing.Hash, error) {
	name := o.Hash().String()
	dir := l.gitPath("objects", name[:2])
	path := filepath.Join(dir, name[2:])
	// go-git keeps a file that is already there, even one a power cut left
	// unfinished.
	if _, err := os.Lstat(path); err == nil && !readable(repo, o.Hash()) {
		if err := os.Remove(path); err != nil {
			return plumbing.ZeroHash, err
		}
	}
	hash, err := repo.Storer.SetEncodedObject(o)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	err = syncPath(path)
	if errors.Is(err, fs.ErrNotExist) {
		return hash, nil // already in a pack
	}
	return hash, errors.Join(err, syncPath(dir), syncPath(filepath.Dir(dir)))
}

func readable(repo *repository, hash plumbing.Hash) bool {
	o, err := repo.Storer.EncodedObject(plumbing.AnyObject, hash)
	if err != nil {
		return false
	}
	r, err := o.Reader()
	if err != nil {
		return false
	}
	_, err = io.Copy(io.Discard, r)
	return errors.Join(err, r.Close()) == nil
}

// moveBranch points the branch HEAD names, or a detached HEAD itself, at hash.
func (l *Library) moveBranch(repo *repository, hash plumbing.Hash) error {
	head, err := repo.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return err
	}
	name := plumbing.HEAD
	if head.Type() == plumbing.SymbolicReference {
		name = head.Target()
	}
	path := l.gitPath(filepath.FromSlash(name.String()))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return l.replace(path, []byte(hash.String()+"\n"))
}

// writeIndex makes the index match tree, so that "git status" tells the truth.
func (l *Library) writeIndex(tree *object.Tree) error {
	idx := &index.Index{Version: 2}
	walker := object.NewTreeWalker(tree, true, nil)
	defer walker.Close()
	for {
		name, e, err := walker.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if e.Mode != filemode.Dir {
			idx.Entries = append(idx.Entries, &index.Entry{Name: name, Hash: e.Hash, Mode: e.Mode})
		}
	}
	var b bytes.Buffer
	if err := index.NewEncoder(&b).Encode(idx); err != nil {
		return err
	}
	return l.replace(l.gitPath("index"), b.Bytes())
}

// loadForHistory is load, except that a repository not yet made is an empty one
// rather than an error.
func (l *Library) loadForHistory(id string) (*repository, error) {
	repo, err := l.load()
	if errors.Is(err, git.ErrRepositoryNotExists) {
		if _, err := os.Lstat(l.gitPath()); errors.Is(err, fs.ErrNotExist) {
			return &repository{tree: &object.Tree{}}, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the history of the recipes cannot be read: %w", err)
	}
	return repo, nil
}

// walk finds the versions of a recipe in the history. unread says why the
// history before the oldest of them could not be looked at, if it could not.
func (l *Library) walk(repo *repository, id string) (versions []Version, unread, err error) {
	name := id + extension
	hashIn := func(t *object.Tree) plumbing.Hash {
		if e, err := t.FindEntry(name); err == nil {
			return e.Hash
		}
		return plumbing.ZeroHash
	}
	for c, tree := repo.head, repo.tree; c != nil && unread == nil; {
		if l.onWalk != nil {
			l.onWalk()
		}
		var parent *object.Commit
		parentTree := &object.Tree{}
		if len(c.ParentHashes) > 0 {
			if parent, unread = repo.CommitObject(c.ParentHashes[0]); unread == nil {
				parentTree, unread = parent.Tree()
			}
			if unread != nil {
				parentTree = &object.Tree{}
			}
		}
		if hash := hashIn(tree); hash != plumbing.ZeroHash && hash != hashIn(parentTree) {
			versions = append(versions, Version{c.Hash.String(), c.Author.When, c.Author.Name, c.Message})
		}
		c, tree = parent, parentTree
	}
	if len(versions) == 0 {
		if unread != nil {
			return nil, unread, fmt.Errorf("the history of the recipes cannot be read: %w", unread)
		}
		if _, err := l.read(id); err != nil {
			return nil, nil, err
		}
	}
	return versions, unread, nil
}

// fileAt returns what the file held after the commit.
func (r *repository) fileAt(commit plumbing.Hash, name string) ([]byte, error) {
	c, err := r.CommitObject(commit)
	if err != nil {
		return nil, err
	}
	f, err := c.File(name)
	if err != nil {
		return nil, err
	}
	content, err := f.Contents()
	return []byte(content), err
}

func blobHash(data []byte) plumbing.Hash { return plumbing.ComputeHash(plumbing.BlobObject, data) }
