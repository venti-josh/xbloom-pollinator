package web

import (
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// The code of commit, from docs/protocol.md.
const cmdCommit = 0x1F42

var began = time.Date(2026, 1, 1, 8, 0, 0, 0, time.Local)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

type rig struct {
	*testing.T
	clock *fakemachine.Clock
	m     *fakemachine.Machine
	o     *link.Owner
	dir   string
	state string
	lib   *library.Library
	svc   *core.Service
	log   *brewlog.Store
	h     http.Handler
	stop  context.CancelFunc // what Until was given
}

// site runs test against the page with a machine that is on, in a synctest
// bubble, which fails if a goroutine is left over.
func site(t *testing.T, test func(r *rig), options ...Option) {
	t.Helper()
	offline(t, func(r *rig) {
		r.clock.Advance(3 * time.Second)
		if st := r.o.Status(); st.Link != link.Connected {
			r.Fatalf("link = %v", st.Link)
		}
		test(r)
	}, options...)
}

// offline is site before the first attempt to connect has come to anything.
func offline(t *testing.T, test func(r *rig), options ...Option) {
	t.Helper()
	dir := t.TempDir()
	recipes := filepath.Join(dir, "recipes")
	must(t, os.Mkdir(recipes, 0o755))
	for _, name := range []string{"one", "two", "three", "four"} {
		must(t, os.WriteFile(filepath.Join(recipes, name+".yaml"), testRecipe(name).YAML(), 0o600))
	}
	synctest.Test(t, func(t *testing.T) {
		r := &rig{T: t, dir: recipes, state: filepath.Join(dir, "state", "state.json")}
		r.clock = fakemachine.NewClock(began, synctest.Wait)
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.m.StartInAuto()
		r.o = link.NewOwner(r.m, r.clock)
		var err error
		r.lib, err = library.Open(recipes)
		must(t, err)
		r.svc, err = core.New(r.lib, r.o, r.state, r.clock)
		must(t, err)
		var until context.Context
		until, r.stop = context.WithCancel(context.Background())
		options = append(options, Until(until), func(s *server) { s.now = r.clock.Now })
		r.log = brewlog.Open(filepath.Join(dir, "brews"))
		r.h = New(r.svc, r.lib, r.o, r.log, options...)

		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { r.o.Run(ctx); close(ended) }()
		defer func() {
			r.stop()
			closed := make(chan struct{})
			go func() { r.svc.Close(); close(closed) }()
			r.until(closed)
			cancel()
			<-ended
		}()
		test(r)
	})
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testRecipe(name string) recipe.Recipe {
	return recipe.Recipe{Name: name, DoseG: 15, Grind: 60, RPM: 120, Pours: []recipe.Pour{
		{VolumeML: 50, TempC: 92, Pattern: recipe.Spiral, Agitate: true, PauseS: 45, FlowRate: 3},
		{VolumeML: 190, TempC: 90, Pattern: recipe.Spiral, PauseS: 5, FlowRate: 3},
	}}
}

// until moves the machine's clock on until c is closed.
func (r *rig) until(c <-chan struct{}) {
	r.Helper()
	for range 900 {
		synctest.Wait()
		select {
		case <-c:
			return
		default:
			r.clock.Advance(100 * time.Millisecond)
		}
	}
	r.Fatal("still running after 90 s")
}

func request(method, target string, form url.Values) *http.Request {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	q := httptest.NewRequest(method, target, body)
	q.Host, q.RemoteAddr = "xbloom.local", "192.168.1.5:50000"
	if form != nil {
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return q
}

type answer struct {
	*httptest.ResponseRecorder
	done chan struct{}
}

func (r *rig) begin(q *http.Request) *answer {
	a := &answer{httptest.NewRecorder(), make(chan struct{})}
	go func() { r.h.ServeHTTP(a, q); close(a.done) }()
	synctest.Wait()
	return a
}

func (a *answer) running() bool {
	synctest.Wait()
	select {
	case <-a.done:
		return false
	default:
		return true
	}
}

// get returns a page, and fails if it does not answer 200.
func (r *rig) get(target string) string {
	r.Helper()
	return r.getStatus(target, http.StatusOK)
}

func (r *rig) getStatus(target string, want int) string {
	r.Helper()
	a := httptest.NewRecorder()
	r.h.ServeHTTP(a, request("GET", target, nil))
	if a.Code != want {
		r.Fatalf("GET %s = %d, want %d: %s", target, a.Code, want, words(a.Body.String()))
	}
	return a.Body.String()
}

// post sends a form, moves the clock until it is answered, and returns where the
// browser is sent.
func (r *rig) post(target string, form url.Values) string {
	r.Helper()
	return r.wait(r.begin(request("POST", target, form)))
}

func (r *rig) wait(a *answer) string {
	r.Helper()
	r.until(a.done)
	if a.Code != http.StatusSeeOther {
		r.Fatalf("answer = %d, want a redirect: %s", a.Code, words(a.Body.String()))
	}
	return a.Header().Get("Location")
}

// follow posts and returns the page the browser ends on.
func (r *rig) follow(target string, form url.Values) string {
	r.Helper()
	return r.get(r.post(target, form))
}

var (
	tags   = regexp.MustCompile(`(?s)<(script|template|noscript).*?</(script|template|noscript)>|<[^>]*>`)
	hidden = regexp.MustCompile(`<(\w+)[^>]* hidden(?:>| [^>]*>)`)
	spaces = regexp.MustCompile(`\s+`)
)

// seen is a page without its hidden elements.
func seen(page string) string {
	for {
		at := hidden.FindStringSubmatchIndex(page)
		if at == nil {
			return page
		}
		name, end, depth := page[at[2]:at[3]], at[1], 1
		same := regexp.MustCompile(`</?` + name + `\b[^>]*>`)
		for depth > 0 {
			next := same.FindStringIndex(page[end:])
			if next == nil {
				return page[:at[0]] // it is never closed
			}
			if depth++; page[end+next[0]+1] == '/' {
				depth -= 2
			}
			end += next[1]
		}
		page = page[:at[0]] + " " + page[end:]
	}
}

// words is the text a person can see on a page.
func words(page string) string {
	text := spaces.ReplaceAllString(html.UnescapeString(tags.ReplaceAllString(seen(page), " ")), " ")
	text = strings.ReplaceAll(text, "\u00a0", " ")
	return strings.TrimSpace(strings.ReplaceAll(text, " ,", ",")) // a comma after bold text
}

func (r *rig) wantWords(page string, want ...string) {
	r.Helper()
	text := words(page)
	for _, w := range want {
		if !strings.Contains(text, w) {
			r.Errorf("page does not say %q: %s", w, text)
		}
	}
}

func (r *rig) wantNoWords(page string, not ...string) {
	r.Helper()
	text := words(page)
	for _, w := range not {
		if strings.Contains(text, w) {
			r.Errorf("page says %q: %s", w, text)
		}
	}
}

var noticeText = regexp.MustCompile(`(?s)class="notice" role="alert">(.+?)</(p|div)>`)

// wantNotice checks that a page answers for what was just refused. The core
// words its refusals, and may word them better one day.
func (r *rig) wantNotice(page string) {
	r.Helper()
	if !noticeText.MatchString(page) {
		r.Errorf("page does not say what went wrong: %s", words(page))
	}
}

// setState has the machine report a state, and waits until that is known.
func (r *rig) setState(code byte) {
	synctest.Wait()
	r.m.SetState(code)
	synctest.Wait()
}

var tokenField = regexp.MustCompile(`name="token" value="([^"]+)"`)

// consent opens the confirm step, reads it and fills it in.
func (r *rig) consent(id string) url.Values {
	r.Helper()
	form := r.asked(id)
	r.clock.Advance(tooSoon)
	return form
}

// asked is what the confirm step sends if Brew is tapped at once.
func (r *rig) asked(id string) url.Values {
	r.Helper()
	found := tokenField.FindStringSubmatch(r.get("/recipes/" + id + "/brew"))
	if found == nil {
		r.Fatal("the confirm step has no token")
	}
	return url.Values{"id": {id}, "token": {found[1]}, "confirmed": {"yes"}}
}

// wantBrews checks how often the machine was told to brew, and did.
func (r *rig) wantBrews(want int) {
	r.Helper()
	synctest.Wait()
	commits := 0
	for _, f := range r.m.Frames() {
		if d, err := protocol.Decode(f.Frame); err == nil && d.Cmd == cmdCommit {
			commits++
		}
	}
	if commits != want || r.m.Starts() != want {
		r.Fatalf("machine received %d commits and began %d brews, want %d", commits, r.m.Starts(), want)
	}
}

// recipeForm is the editor filled in with a recipe.
func recipeForm(name string) url.Values {
	return url.Values{
		"name": {name}, "notes": {""}, "dose": {"15"}, "grind": {"60"}, "rpm": {"120"},
		"pours[0].volume": {"50"}, "pours[0].temp": {"92"}, "pours[0].pattern": {"spiral"}, "pours[0].agitate": {"after"}, "pours[0].pause": {"45"}, "pours[0].flow": {"3.0"},
		"pours[1].volume": {"190"}, "pours[1].temp": {"90"}, "pours[1].pattern": {"spiral"}, "pours[1].pause": {"5"}, "pours[1].flow": {"3.0"},
	}
}

var baseField = regexp.MustCompile(`name="base" value="([^"]+)"`)

// opened is recipeForm as the editor of a saved recipe sends it.
func (r *rig) opened(id string) url.Values {
	r.Helper()
	found := baseField.FindStringSubmatch(r.get("/recipes/" + id))
	if found == nil {
		r.Fatal("the editor does not say which version it shows")
	}
	form := recipeForm(id)
	form.Set("base", found[1])
	return form
}

func (r *rig) recipe(id string) recipe.Recipe {
	r.Helper()
	e, err := r.lib.Get(id)
	must(r.T, err)
	return e.Recipe
}

func (r *rig) count() int {
	r.Helper()
	all, err := r.lib.List()
	must(r.T, err)
	return len(all)
}

func (r *rig) putOnDial(a, b, c string) {
	r.Helper()
	r.post("/dial", url.Values{"a": {a}, "b": {b}, "c": {c}})
	if d := r.svc.Dial(); !d.Slots[0].Known || d.Stale {
		r.Fatalf("dial = %+v", d)
	}
}

// stream reads /events.
type stream struct {
	mu     sync.Mutex
	header http.Header
	code   int
	text   strings.Builder
	done   chan struct{}
	leave  context.CancelFunc
}

func (s *stream) Header() http.Header { return s.header }
func (s *stream) WriteHeader(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.code = code
}
func (s *stream) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(b)
}
func (s *stream) Flush() {}

// events are the ones that have come since the last call.
func (s *stream) events() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.text.Reset()
	return s.text.String()
}

func (s *stream) open() bool {
	synctest.Wait()
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (r *rig) listen() *stream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{header: http.Header{}, code: http.StatusOK, done: make(chan struct{}), leave: cancel}
	go func() { r.h.ServeHTTP(s, request("GET", "/events", nil).WithContext(ctx)); close(s.done) }()
	synctest.Wait()
	return s
}
