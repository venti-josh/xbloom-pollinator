package mcp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/web"
)

const (
	endpoint = "http://xbloom.local/mcp"
	legacy   = "2025-11-25" // with sessions
)

var versions = []string{legacy, sessionless}

// site serves r's server as the main program does, behind Guard, and on a
// loopback address, as an agent on the Pi itself finds it.
func (r *rig) site() *httptest.Server {
	guarded := web.Guard(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { r.s.ServeHTTP(w, q) }))
	h := httptest.NewTestServer(r.T, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		q.RemoteAddr = "192.168.1.5:50000" // the network in memory has none
		q = q.WithContext(context.WithValue(q.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 1, 1), Port: 80}))
		guarded.ServeHTTP(w, q)
	}))
	return h
}

func (r *rig) dial(h *httptest.Server, name, version string) (*agent, error) {
	c, err := sdk.NewClient(&sdk.Implementation{Name: name, Version: "1"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: h.Client()}, &sdk.ClientSessionOptions{ProtocolVersion: version})
	return &agent{r, c}, err
}

func (r *rig) open(h *httptest.Server, name, version string) *agent {
	r.Helper()
	a, err := r.dial(h, name, version)
	must(r.T, err)
	a.status()
	return a
}

func overHTTP(t *testing.T, test func(r *rig, h *httptest.Server, version string), options ...Option) {
	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			kitchen(t, func(r *rig) {
				h := r.site()
				defer h.Close()
				test(r, h, v)
			}, options...)
		})
	}
}

func (s *server) count() (n int) {
	for range s.mcp.Sessions() {
		n++
	}
	return n
}

func TestOverHTTP(t *testing.T) {
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		a := r.open(h, " owner\u202e\n<x>", v)
		if got := a.InitializeResult().ProtocolVersion; got != v {
			t.Errorf("speaks %s", got)
		}
		if (a.ID() != "") != (v == legacy) {
			t.Errorf("session %q", a.ID())
		}
		var saved entryJSON
		a.call("save_recipe", args{"recipe": toJSON(testRecipe("new"))}).ok(&saved)
		history, err := r.lib.History(saved.ID)
		must(t, err)
		if history[0].Author != "agent:owner x" {
			t.Errorf("author = %q", history[0].Author)
		}
		a.call("start_brew", r.brewArgs("one")).ok(nil)
		r.wantBrews(1)
		must(t, a.Close())
		synctest.Wait()
		if n := r.s.count(); n != 0 {
			t.Errorf("%d sessions are left", n)
		}
	})
}

func TestSideBySideOverHTTP(t *testing.T) {
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		a := r.open(h, "claude", v)
		defer a.Close()
		p := r.reach("counting down", a)
		a.begin("start_brew", r.brewArgs("one")).fails("A brew is being started. Wait for it, or cancel it.")
		if a.status(); !p.running() {
			t.Fatal("start_brew has returned")
		}
		a.begin("cancel_brew", nil).ok(nil)
		p.fails(core.ErrCancelled.Message)
		r.wantStopped("counting down")
	})
}

// The client goes away in the middle: once by giving up the call, as after a
// time-out, and once with its whole connection.
func TestClientLeavesAndCallsAgain(t *testing.T) {
	for _, how := range []string{"gives up", "connection lost"} {
		t.Run(how, func(t *testing.T) {
			overHTTP(t, func(r *rig, h *httptest.Server, v string) {
				a := r.open(h, "claude", v)
				defer a.Close()
				in := r.brewArgs("one")
				p := r.reach("counting down", a)
				if how == "gives up" {
					p.leave()
				} else {
					h.CloseClientConnections()
				}
				b := r.open(h, "claude", v)
				defer b.Close()
				b.begin("start_brew", in).fails("A brew is being started. Wait for it, or cancel it.")
				r.play(func() {
					r.clock.Advance(5 * time.Minute)
					r.until(p.done)
					r.wantBrews(1) // it went on
					b.call("start_brew", in).fails("")
					r.wantBrews(1)
					if st := b.status(); st.LastActivity.By != "agent:claude" || !st.CanStartBrew {
						t.Errorf("status = %+v", st)
					}
					b.call("start_brew", in).ok(nil)
					r.wantBrews(2)
				})
			})
		})
	}
}

func TestSessionsAreBounded(t *testing.T) {
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		var all []*agent
		for range maxSessions {
			all = append(all, r.open(h, "claude", legacy))
			time.Sleep(time.Second) // the bubble's clock
		}
		all[0].status() // no longer the oldest
		all = append(all, r.open(h, "claude", legacy))
		synctest.Wait()
		if n := r.s.count(); n != maxSessions {
			t.Errorf("%d sessions", n)
		}
		all[0].status()
		gone := all[1].begin("machine_status", nil)
		<-gone.done
		if !errors.Is(gone.err, sdk.ErrSessionMissing) {
			t.Errorf("err = %v", gone.err)
		}
		again := r.open(h, "claude", legacy) // what a client does then
		again.status()

		time.Sleep(sessionIdle + time.Minute)
		synctest.Wait()
		if n := r.s.count(); n != 0 {
			t.Errorf("%d sessions after a day", n)
		}
		r.open(h, "claude", legacy).Close()
		if n := len(r.s.used); n > 1 {
			t.Errorf("%d sessions are remembered", n)
		}
		for _, a := range append(all, again) {
			a.Close()
		}
	})
}

// After a restart an agent with a session has to open a new one, as it is told
// by a 404. One without goes on as if nothing had happened.
func TestRestart(t *testing.T) {
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		a := r.open(h, "claude", v)
		defer a.Close()
		a.status()
		r.end()
		synctest.Wait()
		until, end := context.WithCancel(context.Background())
		defer end()
		r.s = newServer(r.svc, r.lib, r.o, r.log, Until(until))
		if v == legacy {
			p := a.begin("machine_status", nil)
			<-p.done
			if !errors.Is(p.err, sdk.ErrSessionMissing) {
				t.Errorf("err = %v", p.err)
			}
			a = r.open(h, "claude", v)
			defer a.Close()
		}
		a.status()
	})
}

func TestEnd(t *testing.T) {
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		a := r.open(h, "claude", v)
		p := r.reach("counting down", a)
		r.end()
		closed := make(chan struct{})
		go func() { r.svc.Close(); close(closed) }()
		r.until(closed)
		r.until(p.done)
		synctest.Wait()
		if n := r.s.count(); n != 0 {
			t.Errorf("%d sessions are left", n)
		}
		if _, err := r.dial(h, "claude", v); err == nil {
			t.Error("a new client was let in")
		}
		r.wantStopped("counting down")
		a.Close()
	})
}

// A session in which nothing is going on ends too, and so does a call that waits
// for something other than the machine.
func TestEndWithoutABrew(t *testing.T) {
	never := &http.Client{Transport: xbloom(func(q *http.Request) (*http.Response, error) {
		<-q.Context().Done()
		return nil, q.Context().Err()
	})}
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		idle := r.open(h, "claude", legacy)
		defer idle.Close()
		r.end()
		synctest.Wait()
		if n := r.s.count(); n != 0 {
			t.Errorf("%d sessions are left", n)
		}
	})
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		a := r.open(h, "claude", v)
		defer a.Close()
		p := a.begin("import_share_link", args{"url": shareLink})
		if !p.running() {
			t.Fatal("the import has returned")
		}
		r.end()
		if p.running() {
			t.Error("the import goes on")
		}
		<-p.done
	}, ImportClient(never))
}

func post(t *testing.T, h *httptest.Server, change func(*http.Request), body io.Reader) *http.Response {
	t.Helper()
	q, err := http.NewRequest("POST", endpoint, body)
	must(t, err)
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("Accept", "application/json, text/event-stream")
	change(q)
	res, err := h.Client().Do(q)
	must(t, err)
	res.Body.Close()
	return res
}

func TestRequestLimits(t *testing.T) {
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		plain := func(*http.Request) {}
		for name, c := range map[string]struct {
			change func(*http.Request)
			body   string
			want   int
		}{
			"too large":       {plain, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", maxBody) + `"}}`, http.StatusRequestEntityTooLarge},
			"not JSON":        {plain, `{`, http.StatusBadRequest},
			"empty":           {plain, ``, http.StatusBadRequest},
			"an event stream": {func(q *http.Request) { q.Method = "GET" }, ``, http.StatusMethodNotAllowed},
			"no session":      {func(q *http.Request) { q.Header.Set("Mcp-Session-Id", "gone") }, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, http.StatusNotFound},
			"another site":    {func(q *http.Request) { q.Header.Set("Origin", "http://evil.example") }, `{}`, http.StatusForbidden},
			"another host":    {func(q *http.Request) { q.Host = "evil.example" }, `{}`, http.StatusForbidden},
		} {
			if got := post(t, h, c.change, strings.NewReader(c.body)).StatusCode; got != c.want {
				t.Errorf("%s: %d, want %d", name, got, c.want)
			}
		}
		// A call without a session or a name for the client.
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cancel_brew","arguments":{}}}`
		r.silent(func() { post(t, h, plain, strings.NewReader(body)) })
		synctest.Wait()
		if n := r.s.count(); n != 0 {
			t.Errorf("%d sessions are left", n)
		}
	})
}

// The time limit is for the request's body, not for the call.
func TestSlowCall(t *testing.T) {
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		a := r.open(h, "claude", legacy)
		defer a.Close()
		p := a.begin("start_brew", r.brewArgs("one"))
		time.Sleep(2 * bodyLimit)
		if !p.running() {
			t.Error("the call ended early")
		}
		p.ok(nil)
	})
}

// Two windows of one program share its name, but not what they have seen.
func TestSameNameInTwoSessions(t *testing.T) {
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		a, b := r.open(h, "claude-code", legacy), r.open(h, "claude-code", legacy)
		defer a.Close()
		defer b.Close()
		in := r.brewArgs("one")
		r.play(func() {
			a.call("start_brew", in).ok(nil)
			r.clock.Advance(5 * time.Minute)
			b.status()
			a.call("start_brew", in).fails("")
			r.wantBrews(1)
			b.call("start_brew", in).ok(nil)
			r.clock.Advance(5 * time.Minute)
			a.status()
			b.call("start_brew", in).fails("")
			a.call("start_brew", in).ok(nil)
			r.wantBrews(3)
		})
	})
}

// Some agents open a session for every call. A look under their name is all they
// can show for themselves.
func TestOneSessionPerCall(t *testing.T) {
	overHTTP(t, func(r *rig, h *httptest.Server, v string) {
		call := func(tool string, in args) *reply {
			t.Helper()
			a, err := r.dial(h, "claude-code", v)
			must(t, err)
			defer a.Close()
			return a.call(tool, in)
		}
		in := r.brewArgs("one")
		r.play(func() {
			call("start_brew", in).fails("")
			call("machine_status", nil).ok(nil)
			call("start_brew", in).ok(nil)
			r.clock.Advance(5 * time.Minute)
			call("start_brew", in).fails("") // a replay
			r.wantBrews(1)
			call("machine_status", nil).ok(nil)
			call("start_brew", in).ok(nil)
			r.wantBrews(2)
		})
	})
}

// What is remembered of a session goes with it.
func TestAskingIsForgottenWithTheSession(t *testing.T) {
	kitchen(t, func(r *rig) {
		h := r.site()
		defer h.Close()
		for range 5 {
			a := r.open(h, "claude", legacy)
			a.call("start_brew", args{"recipe_id": "none", "revision": "", "person_confirmed_cup_and_water": true}).fails("")
			a.Close()
			synctest.Wait()
		}
		r.open(h, "claude", legacy).Close()
		if n := len(r.s.asked); n != 0 {
			t.Errorf("%d sessions are remembered", n)
		}
	})
}
