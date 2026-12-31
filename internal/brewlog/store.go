package brewlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrNotFound   = errors.New("There is no such brew.")
	ErrRunning    = errors.New("That brew is still running. Try again when it is done.")
	ErrUnreadable = errors.New("The record of this brew can’t be read.")
	ErrBadVerdict = fmt.Errorf("A rating is 1 to 5, or 0 for none, and a note has at most %d characters.", MaxNote)
	errNotSaved   = errors.New("The record of a brew couldn’t be saved to the memory card.")
)

// MaxNote is the length of a note, in characters.
const MaxNote = 4000

const (
	extension = ".json"
	idFormat  = "2006-01-02-150405"
)

var validID = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-\d{6}(-\d{1,4})?$`)

// Store is a folder with one file for each brew. Its methods may be called from
// any goroutine. No file is ever deleted but by Delete.
type Store struct {
	dir string

	mu      sync.Mutex // held while writing, so that is never done for the link's owner
	heads   map[string]head
	problem error

	liveMu sync.Mutex // never held while writing
	live   *Record
}

// head is a record without its samples, as it was read from a file.
type head struct {
	size   int64
	when   time.Time
	record Record
	err    error
}

// Open returns the store in dir. If the folder can't be used, Problem says so, and
// each write tries again.
func Open(dir string) *Store {
	s := &Store{dir: dir, heads: map[string]head{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepare() // Problem tells about an error
	return s
}

// Warm reads what List needs of every record, so that the first List does not have
// to. On a Pi with years of brews that takes a while, so it lets others in between.
func (s *Store) Warm(ctx context.Context) {
	names, _ := s.names()
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		s.head(name)
		s.mu.Unlock()
	}
}

// settle makes an incomplete record of one whose file says that it is running,
// although it is not the one that is: the end of it was never saved.
func (s *Store) settle(r *Record) {
	if live := s.alive(); r.Outcome != Running || live != nil && live.ID == r.ID {
		return
	}
	var last int64
	for _, list := range [][]Reading{r.Samples.Water, r.Samples.Cup} {
		if n := len(list); n > 0 {
			last = max(last, list[n-1].MS)
		}
	}
	if n := len(r.Samples.Events); n > 0 {
		last = max(last, r.Samples.Events[n-1].MS)
	}
	r.Ended = r.Started.Add(time.Duration(last) * time.Millisecond)
	r.Outcome, r.Reason = Incomplete, "The Pi stopped, or could not save, before the brew had ended."
	r.Derived = Derive(r.Samples, r.Partway)
}

// prepare makes the folder and removes what a cut-off write left. It needs mu.
func (s *Store) prepare() error {
	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return s.failed(err)
	}
	left, _ := filepath.Glob(filepath.Join(s.dir, ".*"+extension+".tmp"))
	for _, path := range left {
		os.Remove(path)
	}
	return nil
}

func (s *Store) failed(err error) error {
	slog.Error("could not save the record of a brew", "error", err)
	s.problem = fmt.Errorf("%w (%w)", errNotSaved, err)
	return s.problem
}

// Problem is what went wrong with the last write, or nil.
func (s *Store) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.problem != nil {
		return errNotSaved
	}
	return nil
}

// Create writes a new record and returns it with its ID, also with an error.
func (s *Store) Create(r Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Version = Version
	name := r.Started.Local().Format(idFormat)
	r.ID = name
	for i := 2; ; i++ {
		if _, err := os.Lstat(s.path(r.ID)); err != nil {
			break
		}
		r.ID = fmt.Sprintf("%s-%d", name, i)
	}
	return r, s.write(r)
}

// Put writes a record that Create has named. One that has ended is no longer Live.
func (s *Store) Put(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.write(r); err != nil {
		return err
	}
	if r.Outcome != Running {
		s.liveMu.Lock()
		if s.live != nil && s.live.ID == r.ID {
			s.live = nil
		}
		s.liveMu.Unlock()
	}
	return nil
}

// Live says how the brew that runs stands. It writes nothing and does not wait for
// a write. The record's samples may only be added to afterwards.
func (s *Store) Live(r Record) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	s.live = &r
}

func (s *Store) alive() *Record {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return s.live
}

// Running returns the brew that runs, if there is one.
func (s *Store) Running() (Record, bool) {
	if r := s.alive(); r != nil && r.Outcome == Running {
		return *r, true
	}
	return Record{}, false
}

// List returns the records without their samples, newest first, and the names of
// the files that can't be read.
func (s *Store) List() (list []Record, unreadable []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.names()
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	live := s.alive()
	for _, name := range names {
		if live != nil && name == live.ID+extension {
			continue
		}
		r, err := s.head(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			unreadable = append(unreadable, name)
		default:
			list = append(list, r)
		}
	}
	if live != nil {
		r := *live
		r.Samples = Samples{}
		list = append(list, r)
	}
	slices.SortStableFunc(list, func(a, b Record) int {
		if c := b.Started.Compare(a.Started); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	return list, unreadable, err
}

// Get returns a whole record.
func (s *Store) Get(id string) (Record, error) {
	if r := s.alive(); r != nil && r.ID == id {
		return *r, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(id)
}

// SetVerdict changes the note and the rating of a brew that has ended. A nil stays
// as it is.
func (s *Store) SetVerdict(id string, note *string, rating *int) (Record, error) {
	if rating != nil && (*rating < 0 || *rating > 5) || note != nil && utf8.RuneCountInString(*note) > MaxNote {
		return Record{}, ErrBadVerdict
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.alive(); r != nil && r.ID == id {
		return Record{}, ErrRunning
	}
	r, err := s.read(id)
	if err != nil {
		return Record{}, err
	}
	was := r.Verdict
	if note != nil {
		r.Verdict.Note = *note
	}
	if rating != nil {
		r.Verdict.Rating = *rating
	}
	if r.Verdict == was {
		return r, nil
	}
	return r, s.write(r)
}

// Delete removes the record of a brew that has ended, for good.
func (s *Store) Delete(id string) error {
	if !validID.MatchString(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.alive(); r != nil && r.ID == id {
		return ErrRunning
	}
	err := os.Remove(s.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	delete(s.heads, id+extension)
	return err
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+extension) }

func (s *Store) names() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	var names []string
	for _, e := range entries {
		if name := e.Name(); filepath.Ext(name) == extension && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}
	return names, err
}

// write replaces a record's file, so that a power cut leaves the old one or the
// new one. It needs mu.
func (s *Store) write(r Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return s.failed(err)
	}
	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return s.failed(err)
	}
	temp := filepath.Join(s.dir, "."+r.ID+extension+".tmp")
	if err := replace(temp, s.path(r.ID), append(data, '\n')); err != nil {
		os.Remove(temp)
		return s.failed(err)
	}
	s.problem = nil
	return nil
}

func replace(temp, path string, data []byte) error {
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *Store) read(id string) (Record, error) {
	if !validID.MatchString(id) {
		return Record{}, ErrNotFound
	}
	data, err := os.ReadFile(s.path(id))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Record{}, ErrNotFound
	case err != nil:
		return Record{}, fmt.Errorf("%w (%w)", ErrUnreadable, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, fmt.Errorf("%w (%w)", ErrUnreadable, err)
	}
	if err := r.check(id); err != nil {
		return Record{}, err
	}
	s.settle(&r)
	return r, nil
}

func (r *Record) check(id string) error {
	if r.Version < 1 || r.Version > Version || r.Started.IsZero() {
		return fmt.Errorf("%w (version %d)", ErrUnreadable, r.Version)
	}
	// Numbers no brew has would make endless work of a chart.
	const longest, heaviest = 24 * 60 * 60 * 1000, 100000
	for _, list := range [][]Reading{r.Samples.Water, r.Samples.Cup} {
		for _, v := range list {
			if v.MS < 0 || v.MS > longest || math.Abs(v.G) > heaviest {
				return fmt.Errorf("%w (a weight of %g g after %d ms)", ErrUnreadable, v.G, v.MS)
			}
		}
	}
	r.ID = id
	return nil
}

// head returns a record without its samples, which it reads only if the file has
// changed. It needs mu.
func (s *Store) head(name string) (Record, error) {
	info, err := os.Stat(filepath.Join(s.dir, name))
	if err != nil {
		return Record{}, err
	}
	h, ok := s.heads[name]
	if !ok || h.size != info.Size() || !h.when.Equal(info.ModTime()) {
		h = head{size: info.Size(), when: info.ModTime()}
		h.record, h.err = s.readHead(name)
		if h.err == nil && h.record.Outcome == Running {
			h.record, h.err = s.read(h.record.ID)
			h.record.Samples = Samples{}
			if h.record.Outcome == Running { // it is the live one, and will not be for ever
				return h.record, h.err
			}
		}
		s.heads[name] = h
	}
	return h.record, h.err
}

func (s *Store) readHead(name string) (Record, error) {
	id := strings.TrimSuffix(name, extension)
	if !validID.MatchString(id) {
		return Record{}, ErrUnreadable
	}
	f, err := os.Open(filepath.Join(s.dir, name))
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	// The samples are not looked at, so a file that was cut off in them has to be
	// told by its end.
	tail := make([]byte, 2)
	if _, err := f.Seek(-2, io.SeekEnd); err != nil {
		return Record{}, ErrUnreadable
	}
	if _, err := io.ReadFull(f, tail); err != nil || !bytes.Contains(tail, []byte("}")) {
		return Record{}, ErrUnreadable
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Record{}, err
	}

	d := json.NewDecoder(f)
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return Record{}, ErrUnreadable
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return Record{}, ErrUnreadable
		}
		if key == "samples" && fields["verdict"] != nil {
			break // they come last in what this program writes
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return Record{}, ErrUnreadable
		}
		if key != "samples" {
			fields[key.(string)] = value
		}
	}
	var r Record
	data, err := json.Marshal(fields)
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		return Record{}, ErrUnreadable
	}
	return r, r.check(id)
}
