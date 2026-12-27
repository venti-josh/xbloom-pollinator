package library

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Deletion is a recipe that was deleted and can be restored.
type Deletion struct {
	ID      string
	Name    string // the last it had
	When    time.Time
	Author  string // who deleted it: "owner" or "agent:<client name>"
	Version string // what to give GetVersion or Restore: the newest that can be restored
}

// lostContent is what a recipe's file held after a commit, but cannot be read.
type lostContent struct {
	commit, blob plumbing.Hash
	renamed      bool // a newer name has been read since
}

// trail is what history says about one ID.
type trail struct {
	name    string // the newest that could be read
	version string // the newest commit whose content can be restored
	deleted bool
	when    time.Time
	author  string
	order   int // of the deletion among the commits
	// lost are the contents newer than version that could not be read, oldest
	// first. While there are any, version may not be the newest that can be
	// restored.
	lost []lostContent
}

// trails is what history says up to the commit head. History only grows, so it
// is read once, and afterwards only the commits that are new. A part that cannot
// be read is tried again after brokenAgain, or a restart.
type trails struct {
	mu    sync.Mutex // taken before Library.mu
	head  plumbing.Hash
	count int
	byID  map[string]trail
	// broken is when the history was last found not to be readable to its
	// start, zero if it was.
	broken time.Time
}

const brokenAgain = time.Hour

// Deleted returns the recipes that were deleted and can be restored, the latest
// deletion first. One that has a file again is not among them, nor one that no
// version can be restored of, nor one whose newest content cannot be read for
// now: an older one is not passed off as the last.
//
// It may write to history. If a recipe's file has been removed by hand, it first
// makes the commit that the next change would make, recording every change made
// outside the app that is still pending.
//
// The first call reads the whole history, which takes a while for a long one, so
// callers should warm it with a call in the background. Later calls read what is
// new. Saves do not wait for the reading.
func (l *Library) Deleted() ([]Deletion, error) {
	l.seen.mu.Lock()
	defer l.seen.mu.Unlock()

	l.mu.Lock()
	generation := l.generation.Load()
	repo, err := l.loadForHistory("")
	if err == nil && l.removedByHand(repo) {
		// Listed or not, it is still in history: say why and go on.
		if err := l.sweep(repo); err != nil {
			slog.Warn("cannot record that a recipe was removed", "error", err)
		}
	}
	l.mu.Unlock()
	if err == nil {
		err = l.follow(repo)
	}
	if err == nil {
		readLost(repo, l.seen.byID)
	}
	if l.generation.Load() != generation {
		err = errSetAside
		l.seen.head = plumbing.ZeroHash
	}
	if err != nil {
		return nil, fmt.Errorf("list deleted recipes: %w", err)
	}

	var ids []string
	for id, t := range l.seen.byID {
		if !t.deleted || t.version == "" || len(t.lost) > 0 {
			continue
		}
		// Anything at all under the name, recorded or not, takes its place.
		if _, err := os.Lstat(l.path(id)); errors.Is(err, fs.ErrNotExist) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(l.seen.byID[b].order, l.seen.byID[a].order), cmp.Compare(a, b))
	})
	list := make([]Deletion, len(ids))
	for i, id := range ids {
		t := l.seen.byID[id]
		list[i] = Deletion{ID: id, Name: t.name, When: t.when, Author: t.author, Version: t.version}
	}
	return list, nil
}

// removedByHand reports whether a recipe in the last commit has no file.
func (l *Library) removedByHand(repo *repository) bool {
	return slices.ContainsFunc(repo.tree.Entries, func(e object.TreeEntry) bool {
		if _, ok := recipeID(e); !ok {
			return false
		}
		_, err := os.Lstat(l.path(strings.TrimSuffix(e.Name, extension)))
		return errors.Is(err, fs.ErrNotExist)
	})
}

// recipeID returns the ID of the recipe a tree entry holds, if it holds one.
func recipeID(e object.TreeEntry) (string, bool) {
	id, ok := strings.CutSuffix(e.Name, extension)
	return id, ok && validID(id) && e.Mode != filemode.Dir
}

// follow brings l.seen up to repo's newest commit. As in walk, the history ends
// where it can no longer be read: what is older could not be restored.
func (l *Library) follow(repo *repository) error {
	seen := &l.seen
	if !seen.broken.IsZero() && time.Since(seen.broken) > brokenAgain {
		seen.head = plumbing.ZeroHash
	}
	var newer []plumbing.Hash // newest first
	var found *object.Commit  // the one seen last time
	var unread error
	for c := repo.head; c != nil; {
		if c.Hash == seen.head {
			found = c
			break
		}
		newer = append(newer, c.Hash)
		if len(c.ParentHashes) == 0 {
			break
		}
		c, unread = repo.CommitObject(c.ParentHashes[0])
		if unread != nil {
			c = nil
		}
	}

	before := &object.Tree{}
	byID, count := map[string]trail{}, 0
	if found != nil {
		var err error
		if before, err = found.Tree(); err != nil {
			seen.head = plumbing.ZeroHash
			return fmt.Errorf("the history of the recipes cannot be read: %w", err)
		}
		byID, count = maps.Clone(seen.byID), seen.count
	}
	read := 0
	for _, hash := range slices.Backward(newer) {
		if l.onWalk != nil {
			l.onWalk()
		}
		c, err := repo.CommitObject(hash)
		var tree *object.Tree
		if err == nil {
			tree, err = c.Tree()
		}
		if err != nil { // a break: nothing older counts
			unread, before = err, &object.Tree{}
			byID, read = map[string]trail{}, 0
			continue
		}
		read++
		count++
		l.addCommit(repo, byID, before, tree, c, count)
		before = tree
	}
	if unread != nil && read == 0 {
		return fmt.Errorf("the history of the recipes cannot be read: %w", unread)
	}
	seen.byID, seen.count, seen.head = byID, count, plumbing.ZeroHash
	if repo.head != nil {
		seen.head = repo.head.Hash
	}
	switch {
	case unread != nil:
		slog.Warn("part of the history of the recipes cannot be read: what was deleted before it is not listed", "error", unread)
		seen.broken = time.Now()
	case found == nil:
		seen.broken = time.Time{}
	}
	return nil
}

// addCommit adds to byID one commit, which turned the tree before into tree.
func (l *Library) addCommit(repo *repository, byID map[string]trail, before, tree *object.Tree, c *object.Commit, order int) {
	for _, e := range tree.Entries {
		id, ok := recipeID(e)
		if old, err := before.FindEntry(e.Name); !ok || err == nil && old.Hash == e.Hash {
			continue
		}
		t := byID[id]
		t.deleted = false
		data, err := repo.blob(e.Hash)
		if err != nil {
			if _, told := l.warned.LoadOrStore("history "+e.Hash.String(), true); !told {
				slog.Warn("cannot read a version of a recipe in history: it is not listed as deleted until it can be", "file", e.Name, "error", err)
			}
			t.lost = append(t.lost, lostContent{commit: c.Hash, blob: e.Hash})
		} else {
			t.read(data, c.Hash)
		}
		byID[id] = t
	}
	for _, e := range before.Entries {
		id, ok := recipeID(e)
		if _, err := tree.FindEntry(e.Name); !ok || err == nil {
			continue
		}
		t := byID[id]
		t.deleted, t.when, t.author, t.order = true, c.Author.When, c.Author.Name, order
		byID[id] = t
	}
}

// read takes in what the file held after a commit, newer than all read so far.
func (t *trail) read(data []byte, commit plumbing.Hash) {
	r, err := recipe.Parse(data)
	if err != nil {
		return
	}
	t.name = r.Name
	for i := range t.lost {
		t.lost[i].renamed = true
	}
	if len(r.Validate()) == 0 {
		t.version, t.lost = commit.String(), nil
	}
}

// readLost tries again to read what could not be, newest first. One that can be
// restored is the version to offer; one that cannot makes way for those before.
func readLost(repo *repository, byID map[string]trail) {
	for id, t := range byID {
		for len(t.lost) > 0 {
			last := t.lost[len(t.lost)-1]
			data, err := repo.blob(last.blob)
			if err != nil {
				break
			}
			t.lost = t.lost[:len(t.lost)-1]
			r, err := recipe.Parse(data)
			if err != nil {
				continue
			}
			if !last.renamed {
				t.name = r.Name
				for i := range t.lost {
					t.lost[i].renamed = true
				}
			}
			if len(r.Validate()) == 0 {
				t.version, t.lost = last.commit.String(), nil
			}
		}
		byID[id] = t
	}
}

// blob returns the content of a file in history.
func (r *repository) blob(hash plumbing.Hash) ([]byte, error) {
	b, err := r.BlobObject(hash)
	if err != nil {
		return nil, err
	}
	content, err := b.Reader()
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(content)
	return data, errors.Join(err, content.Close())
}
