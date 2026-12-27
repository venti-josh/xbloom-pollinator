package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func guarded(q *http.Request, hosts ...string) int {
	w := httptest.NewRecorder()
	Guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }), hosts...).ServeHTTP(w, q)
	if w.Code == http.StatusTeapot {
		return http.StatusOK
	}
	return w.Code
}

func TestRefusesPublicAddress(t *testing.T) {
	for address, want := range map[string]int{
		"127.0.0.1:1": 200, "192.168.1.5:1": 200, "10.1.2.3:1": 200, "172.16.0.9:1": 200, "169.254.3.4:1": 200,
		"[::1]:1": 200, "[fe80::1%wlan0]:1": 200, "[fd12::9]:1": 200, "[::ffff:192.168.1.5]:1": 200,
		"8.8.8.8:1": 403, "172.32.0.1:1": 403, "100.64.0.1:1": 403, "[2001:db8::1]:1": 403, "[::ffff:8.8.8.8]:1": 403,
		"0.0.0.0:1": 403, "[::]:1": 403, "224.0.0.1:1": 403, "": 403, "nonsense": 403, "@": 403,
	} {
		q := request("GET", "/", nil)
		q.RemoteAddr = address
		if got := guarded(q); got != want {
			t.Errorf("from %q = %d, want %d", address, got, want)
		}
		q.Header.Set("X-Forwarded-For", "192.168.1.5")
		q.Header.Set("X-Real-Ip", "192.168.1.5")
		q.Header.Set("Forwarded", "for=192.168.1.5")
		if got := guarded(q); got != want {
			t.Errorf("from %q with X-Forwarded-For = %d, want %d", address, got, want)
		}
	}
	q := request("GET", "/", nil)
	q.RemoteAddr = "192.168.1.5:1"
	q.Header.Set("X-Forwarded-For", "8.8.8.8")
	if got := guarded(q); got != 200 {
		t.Errorf("X-Forwarded-For was believed: %d", got)
	}
}

func TestRefusesOtherHosts(t *testing.T) {
	for host, want := range map[string]int{
		"xbloom.local": 200, "XBLOOM.local:80": 200, "xbloom.local.": 200, "localhost:8080": 200, "192.168.1.7": 200,
		"127.0.0.1:8080": 200, "[::1]:8080": 200, "[fe80::1]": 200, "[::ffff:10.0.0.2]:80": 200,
		"evil.example": 403, "xbloom.local.evil.example": 403, "8.8.8.8": 403, "[2001:db8::1]": 403, "": 403,
		"xbloom.local:80:80": 403, "xbloom.local@evil.example": 403, "2130706433": 403, "127.1": 403, "[::1": 403,
	} {
		q := request("GET", "/", nil)
		q.Host = host
		if got := guarded(q); got != want {
			t.Errorf("host %q = %d, want %d", host, got, want)
		}
	}
	q := request("GET", "/", nil)
	q.Host = "coffee.local:8080"
	if guarded(q) != 403 || guarded(q, "coffee.local") != 200 {
		t.Error("the host name cannot be chosen")
	}
	q.Host = "xbloom.local"
	if guarded(q, "coffee.local") != 403 {
		t.Error("the usual name holds beside a chosen one")
	}
}

func TestRefusesCrossSitePosts(t *testing.T) {
	site(t, func(r *rig) {
		brew := r.consent("one")
		for _, path := range []string{"/recipes", "/recipes/one", "/recipes/one/delete", "/recipes/one/restore", "/import", "/dial", "/brew", "/cancel", "/release", "/acquire", "/settings"} {
			for _, header := range []http.Header{
				{"Origin": {"http://evil.example"}}, {"Origin": {"null"}}, {"Sec-Fetch-Site": {"cross-site"}}, {"Sec-Fetch-Site": {"same-site"}},
			} {
				q := request("POST", path, brew)
				q.Header.Set("Origin", header.Get("Origin"))
				if header.Get("Origin") == "" {
					q.Header.Del("Origin")
				}
				q.Header.Set("Sec-Fetch-Site", header.Get("Sec-Fetch-Site"))
				w := httptest.NewRecorder()
				r.h.ServeHTTP(w, q)
				if w.Code != http.StatusForbidden {
					r.Errorf("POST %s with %v = %d", path, header, w.Code)
				}
			}
		}
		r.wantBrews(0)
		if r.count() != 4 {
			r.Error("the library changed")
		}

		q := request("POST", "/settings", url.Values{"agents": {"off"}})
		q.Header.Set("Origin", "http://xbloom.local")
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, q)
		if w.Code != http.StatusSeeOther {
			r.Errorf("the page's own form = %d", w.Code)
		}
	})
}

// The whole handler is behind the guard, and pages can only use what is theirs.
func TestEveryAnswerIsProtected(t *testing.T) {
	site(t, func(r *rig) {
		for _, path := range []string{"/", "/recipes/one", "/events", "/api/status", "/static/app.js", "/nothing"} {
			q := request("GET", path, nil)
			q.RemoteAddr = "8.8.8.8:4"
			w := httptest.NewRecorder()
			r.h.ServeHTTP(w, q)
			if w.Code != http.StatusForbidden {
				r.Errorf("GET %s from outside = %d", path, w.Code)
			}
		}
		w := httptest.NewRecorder()
		r.h.ServeHTTP(w, request("GET", "/", nil))
		policy := w.Header().Get("Content-Security-Policy")
		if !strings.Contains(policy, "default-src 'none'") || strings.Contains(policy, "unsafe") {
			r.Errorf("policy = %q", policy)
		}
		// With no-referrer a browser sends "Origin: null" from our own forms.
		if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
			r.Errorf("referrer policy = %q", got)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			r.Errorf("headers = %v", w.Header())
		}
	})
}

func TestBodyLimit(t *testing.T) {
	site(t, func(r *rig) {
		form := recipeForm("big")
		form.Set("notes", strings.Repeat("a", 1<<20))
		for _, path := range []string{"/recipes", "/recipes/one", "/import", "/brew", "/cancel", "/settings"} {
			w := httptest.NewRecorder()
			r.h.ServeHTTP(w, request("POST", path, form))
			if w.Code != http.StatusRequestEntityTooLarge {
				r.Errorf("POST %s of 1 MB = %d", path, w.Code)
			}
		}
		if r.count() != 4 {
			r.Error("the library changed")
		}
	})
}
