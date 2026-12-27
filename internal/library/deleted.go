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

// trail is what history says about one ID.
type trail struct {
	name    string // the newest that could be read
	version string // the newest commit whose content can be restored
	deleted bool
	when    time.Time
	author  string
	order   int // of the deletion among the commits
}

// trails is what history says up to the commit head. History only grows, so it
// is read once, and afterwards only the commits that are new.
type trails struct {
	mu    sync.Mutex // taken before Library.mu
	head  plumbing.Hash
	count int
	byID  map[string]trail
}

// Deleted returns the recipes that were deleted and can be restored, the latest
// deletion first. One that has a file again is not among them, nor one that no
// version can be restored of. A file removed by hand is first recorded, like any
// change made outside the app.
//
// The first call reads the whole history, which takes a while for a long one;
// later calls read what is new. Saves do not wait for the reading.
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
	if l.generation.Load() != generation {
		err = errSetAside
		l.seen.head = plumbing.ZeroHash
	}
	if err != nil {
		return nil, fmt.Errorf("list deleted recipes: %w", err)
	}

	var ids []string
	for id, t := range l.seen.byID {
		if !t.deleted || t.version == "" {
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
		addCommit(repo, byID, before, tree, c, count)
		before = tree
	}
	if unread != nil && read == 0 {
		return fmt.Errorf("the history of the recipes cannot be read: %w", unread)
	}
	seen.byID, seen.count, seen.head = byID, count, plumbing.ZeroHash
	// What could not be read may be readable next time.
	if unread == nil && repo.head != nil {
		seen.head = repo.head.Hash
	}
	return nil
}

// addCommit adds to byID one commit, which turned the tree before into tree.
func addCommit(repo *repository, byID map[string]trail, before, tree *object.Tree, c *object.Commit, order int) {
	for _, e := range tree.Entries {
		id, ok := recipeID(e)
		if old, err := before.FindEntry(e.Name); !ok || err == nil && old.Hash == e.Hash {
			continue
		}
		t := byID[id]
		t.deleted = false
		if data, err := repo.blob(e.Hash); err == nil {
			if r, err := recipe.Parse(data); err == nil {
				t.name = r.Name
				if len(r.Validate()) == 0 {
					t.version = c.Hash.String()
				}
			}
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
