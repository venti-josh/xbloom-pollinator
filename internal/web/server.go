// Package web is the page the owner opens on his phone or laptop. It shows what
// the core knows and asks it for things. Every rule about the machine is the
// core's, and what the page does, it does as the owner.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/share"
)

// owner is the author of everything done here. There is no way to be another.
const owner = "owner"

const (
	maxBody   = 64 << 10
	bodyLimit = 15 * time.Second
	// answerLimit covers the slowest answer, a brew with a machine that says
	// nothing, more than twice over.
	answerLimit = 2 * time.Minute

	shelfSize = 32 // how many drafts, notices and brews are remembered
)

//go:embed templates static
var files embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{"asset": asset, "tie": tie}).ParseFS(files, "templates/*.html"))

var assets = sync.OnceValue(func() map[string]string {
	urls := map[string]string{}
	names, _ := fs.Glob(files, "static/*")
	for _, name := range names {
		data, _ := files.ReadFile(name)
		sum := sha256.Sum256(data)
		urls[strings.TrimPrefix(name, "static/")] = "/" + name + "?v=" + hex.EncodeToString(sum[:6])
	}
	return urls
})

// asset is the address of a static file, which changes with what is in it.
func asset(name string) string { return assets()[name] }

// tie keeps a number and its unit on one line, and a range.
func tie(s string) string {
	return ranges.ReplaceAllString(units.ReplaceAllString(s, "$1\u00a0$2"), "from\u00a0$1\u00a0to\u00a0$2")
}

var (
	units  = regexp.MustCompile(`([0-9]) (g|ml|ml/s|°C|s)\b`)
	ranges = regexp.MustCompile(`from ([0-9.]+) to ([0-9.]+)`)
)

type server struct {
	svc    *core.Service
	lib    *library.Library
	owner  *link.Owner
	log    *brewlog.Store
	now    func() time.Time
	hosts  []string
	until  context.Context
	client *http.Client // for the import; nil is the usual one

	streams chan struct{} // a place for each
	setting sync.Mutex    // from reading the settings to changing them
	water   waterMemo

	// historyTime is how long the history page reads old versions for.
	historyTime time.Duration
	lastCancel  lastCancel

	// Calls to the core that have not returned.
	starting, writing, cancelling atomic.Int32

	notices shelf[notice]
	drafts  shelf[*editor]
	brews   shelf[*attempt]
	asked   shelf[time.Time] // when each token's question was asked
	created shelf[*creation]
	imports shelf[[]share.Note]
	past    past
	bin     bin
}

// Option changes what New returns.
type Option func(*server)

// Hosts sets the names the page is reached by, instead of xbloom.local.
func Hosts(names ...string) Option { return func(s *server) { s.hosts = names } }

// Until ends the live updates of open pages with ctx, and refuses new ones. They
// would keep http.Server.Shutdown waiting otherwise.
func Until(ctx context.Context) Option { return func(s *server) { s.until = ctx } }

// ImportClient sets what fetches a shared recipe from xBloom.
func ImportClient(c *http.Client) Option { return func(s *server) { s.client = c } }

// New returns the page and its JSON, already behind Guard.
func New(svc *core.Service, lib *library.Library, owner *link.Owner, log *brewlog.Store, options ...Option) http.Handler {
	s := &server{svc: svc, lib: lib, owner: owner, log: log, now: time.Now, until: context.Background(), streams: make(chan struct{}, maxStreams), historyTime: historyTime}
	for _, o := range options {
		o(s)
	}
	s.bin.warm(lib.Deleted)
	mux := http.NewServeMux()
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /{$}":                   s.home,
		"GET /dials":                 s.dials,
		"GET /settings":              s.showSettings,
		"GET /recipes/new":           s.newRecipe,
		"GET /recipes/{id}":          s.editRecipe,
		"GET /recipes/{id}/brew":     s.confirm,
		"GET /recipes/{id}/history":  s.history,
		"POST /recipes":              s.save,
		"POST /recipes/{id}":         s.save,
		"POST /recipes/{id}/delete":  s.remove,
		"POST /recipes/{id}/restore": s.restore,
		"POST /import":               s.importRecipe,
		"POST /dial":                 s.dial,
		"POST /brew":                 s.brew,
		"POST /cancel":               s.cancel,
		"POST /release":              s.release,
		"POST /acquire":              s.acquire,
		"POST /settings":             s.settings,
		"GET /brews":                 s.listBrews,
		"GET /brews/now":             s.brewNow,
		"GET /brews/{id}":            s.showBrew,
		"POST /brews/{id}/verdict":   s.verdict,
		"POST /brews/{id}/delete":    s.deleteBrew,
		"GET /events":                s.events,

		"GET /api/status":               s.apiStatus,
		"GET /api/dial":                 s.apiDial,
		"GET /api/settings":             s.apiSettings,
		"GET /api/recipes":              s.apiRecipes,
		"GET /api/recipes/{id}":         s.apiRecipe,
		"GET /api/recipes/{id}/history": s.apiHistory,
		"/api/": func(w http.ResponseWriter, _ *http.Request) {
			apiError(w, http.StatusNotFound, "There is nothing here.")
		},

		"GET /static/": static,
		"/": func(w http.ResponseWriter, _ *http.Request) {
			s.message(w, http.StatusNotFound, notice{Text: "There is no such page."})
		},
	} {
		mux.HandleFunc(pattern, h)
	}
	return Guard(s.prepare(mux), s.hosts...)
}

// Server returns an http.Server with the limits this page needs. It has no
// timeout for whole requests, because a brew takes 40 s to answer and the live
// updates never end: the page's handler sets its own for each.
func Server(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
}

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// prepare sets the headers and limits of every answer, and reads the form of a
// POST.
func (s *server) prepare(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Not no-referrer: browsers then send "Origin: null" with our own forms,
		// and Guard refuses them.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")

		limits := http.NewResponseController(w) // a test's recorder has none
		limits.SetWriteDeadline(time.Now().Add(answerLimit))
		if r.Method == http.MethodPost {
			limits.SetReadDeadline(time.Now().Add(bodyLimit))
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			if err := r.ParseForm(); err != nil {
				status, n := http.StatusBadRequest, notice{Text: "The Pi couldn’t read that form. Go back and try again."}
				if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
					status, n.Text = http.StatusRequestEntityTooLarge, "That is too much text. Go back and shorten it."
				}
				s.message(w, status, n)
				return
			}
			limits.SetReadDeadline(time.Time{})
		}
		next.ServeHTTP(w, r)
	})
}

func static(w http.ResponseWriter, r *http.Request) {
	if asset(strings.TrimPrefix(r.URL.Path, "/static/")) == r.URL.Path+"?"+r.URL.RawQuery {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.FileServerFS(files).ServeHTTP(w, r)
}

// notice is something said once, on the page the browser is sent to.
type notice struct {
	Text           string
	Items          []string
	Link, LinkText string
	GetBack        string // the ID of a deleted recipe
	machine        bool   // about the state of the machine, which the status tells
}

// page is what every template gets.
type page struct {
	Title   string
	Notice  notice
	Status  Status
	Home    bool   // the page with the recipes, from which the settings are reached
	Card    bool   // the page shows the status, and not only the bar with Cancel
	Editing bool   // Cancel takes along what was typed
	Asking  bool   // a brew can be sent from this page, so it has Cancel from the start
	Recipe  string // the ID of the one that is about to be brewed
	Now     string
	Body    any
}

// render answers with a page, or with a plain sentence if that cannot be made.
func (s *server) render(w http.ResponseWriter, status int, name string, p page) {
	if p.Status.Link == "" {
		p.Status = s.look().view()
	}
	p.Now = clock(s.now(), s.now())
	var out bytes.Buffer
	if err := pages.ExecuteTemplate(&out, name, p); err != nil {
		slog.Error("could not make a page", "page", name, "error", err)
		http.Error(w, "The Pi couldn’t make this page. If the machine is brewing, stop it at the machine.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(out.Bytes())
}

// message answers with a sentence alone.
func (s *server) message(w http.ResponseWriter, status int, n notice) {
	s.render(w, status, "message", page{Title: "xBloom", Notice: n})
}

// send ends a POST by sending the browser on, so that a reload does not repeat
// it. Script gets the address as JSON, because a redirect is hidden from it.
func send(w http.ResponseWriter, r *http.Request, to string) { reply(w, r, to, "") }

// reply is send with what there is to say, for script that stays on its page.
func reply(w http.ResponseWriter, r *http.Request, to, text string) {
	if r.Header.Get("Accept") == "application/json" {
		writeJSON(w, http.StatusOK, struct {
			Location string `json:"location"`
			Text     string `json:"text,omitempty"`
		}{to, text})
		return
	}
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// tell is send with a notice to show there. to has no query yet.
func (s *server) tell(w http.ResponseWriter, r *http.Request, to string, n notice) {
	reply(w, r, to+"?n="+s.notices.put(n), n.Text)
}

func (s *server) noticeOf(r *http.Request) notice {
	n, _ := s.notices.get(r.URL.Query().Get("n"))
	return n
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		slog.Error("could not write JSON", "error", err)
		status, data = http.StatusInternalServerError, []byte(`{"error":"The Pi couldn’t write this answer."}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(data, '\n'))
}

// shelf remembers the last few of something by name, in memory only.
type shelf[T any] struct {
	mu    sync.Mutex
	items map[string]T
	order []string
}

// put remembers item under a name nobody can guess.
func (h *shelf[T]) put(item T) string {
	name := rand.Text()
	h.claim(name, item)
	return name
}

func (h *shelf[T]) get(name string) (T, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.items[name]
	return item, ok
}

// claim remembers item under name, unless there is one already: it returns that.
func (h *shelf[T]) claim(name string, item T) (there T, taken bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if there, taken = h.items[name]; taken {
		return there, true
	}
	if h.items == nil {
		h.items = map[string]T{}
	}
	if len(h.order) == shelfSize {
		delete(h.items, h.order[0])
		h.order = append(h.order[:0], h.order[1:]...)
	}
	h.items[name], h.order = item, append(h.order, name)
	return item, false
}
