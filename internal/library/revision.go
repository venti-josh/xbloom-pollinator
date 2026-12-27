package library

import (
	"errors"
	"fmt"
	"slices"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// A revision says what a recipe's file holds: the hash git gives its content, so
// a change made by hand counts as soon as the file is written, and the same
// content has the same revision. It is Entry.Revision, and "" is the revision
// of a recipe that is not there. It is not Version.Hash, which names a commit.
//
// SaveIf, DeleteIf and RestoreIf change a recipe only if it is still at the
// revision the caller's change is based on, and otherwise return a
// *ConflictError.

// ConflictError is the refusal of a change based on a revision that the recipe
// is no longer at. Nothing was changed.
type ConflictError struct {
	ID string
	// Current is the recipe as it is now. If it has been deleted, only its ID is
	// set and Current.Revision is "".
	Current Entry
}

func (e *ConflictError) Error() string {
	if e.Current.Revision == "" {
		return "recipe " + e.ID + " has been deleted since the version this is based on"
	}
	return "recipe " + e.ID + " has changed since the version this is based on"
}

// SaveIf is Save if the recipe is still at the revision base, and returns it as
// saved, with its new revision. A new recipe, one without an ID, has no base.
// Saving what the recipe already holds succeeds whatever the base, and writes
// nothing of its own. If the last commit does not hold the file, as after a save
// that failed or an edit by hand, it is first recorded as any change made
// outside the app, and the answer is an error if it cannot be.
func (l *Library) SaveIf(r recipe.Recipe, base, author string) (Entry, error) {
	_, saved, err := l.save(r, &base, author)
	return saved, err
}

// DeleteIf is Delete if the recipe is still at the revision base.
func (l *Library) DeleteIf(id, base, author string) error {
	return l.delete(id, &base, author)
}

// RestoreIf is Restore if the recipe is still at the revision base, "" for one
// that is deleted, and returns it as restored. Restoring what the recipe already
// holds succeeds whatever the base, as with SaveIf.
func (l *Library) RestoreIf(id, hash, base, author string) (Entry, error) {
	return l.restore(id, hash, &base, author)
}

// revisionOf returns the revision of what a file holds, nil if there is none.
func revisionOf(data []byte) string {
	if data == nil {
		return ""
	}
	return blobHash(data).String()
}

// entryOf reads the content of a recipe's file.
func entryOf(id string, data []byte) Entry {
	e := Entry{Recipe: recipe.Recipe{ID: id}, Revision: revisionOf(data)}
	if data == nil {
		return e
	}
	r, err := recipe.Parse(data)
	if err != nil {
		e.ParseError = err.Error()
		return e
	}
	r.ID = id
	e.Recipe, e.Problems = r, r.Validate()
	return e
}

// checkBase refuses a change based on another revision than the one the recipe
// is at. A nil base is a change made whatever the recipe holds.
func checkBase(id string, current []byte, base *string) error {
	if base == nil || *base == revisionOf(current) {
		return nil
	}
	return &ConflictError{ID: id, Current: entryOf(id, current)}
}

// ErrUnreadableVersion is returned for a version that history should hold but
// that can no longer be read.
var ErrUnreadableVersion = errors.New("that version cannot be read")

// GetVersion returns the recipe as it was at a version from its History, whose
// hash that is, so that it can be looked at before it is restored. As with Get,
// content that does not parse or validate is not an error: the Entry says what
// is wrong with it. Entry.Revision is that of the old content. Anything that is
// not a version of this recipe is ErrNotFound.
func (l *Library) GetVersion(id, hash string) (Entry, error) {
	if !validID(id) {
		return Entry{}, ErrBadID
	}
	// As in History, the lock is held only to find the newest commit.
	l.mu.Lock()
	generation := l.generation.Load()
	repo, err := l.loadForHistory(id)
	l.mu.Unlock()
	var data []byte
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrUnreadableVersion, err)
	} else {
		data, err = l.versionOf(repo, id, hash)
	}
	if err != nil {
		if l.generation.Load() != generation {
			err = errSetAside
		}
		return Entry{}, fmt.Errorf("read a version of %s: %w", id, err)
	}
	return entryOf(id, data), nil
}

// versionOf returns what a recipe's file held at a version.
func (l *Library) versionOf(repo *repository, id, hash string) ([]byte, error) {
	versions, unread, err := l.walk(repo, id)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrUnreadableVersion, err)
	}
	if !slices.ContainsFunc(versions, func(v Version) bool { return v.Hash == hash }) {
		// Behind a break in the history there is no telling what was.
		if unread != nil && plumbing.IsHash(hash) {
			return nil, fmt.Errorf("%w: %w", ErrUnreadableVersion, unread)
		}
		return nil, ErrNotFound
	}
	data, err := repo.fileAt(plumbing.NewHash(hash), id+extension)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadableVersion, err)
	}
	return data, nil
}
