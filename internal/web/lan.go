package web

import (
	"net/http"
	"net/netip"
	"strings"
)

const defaultHost = "xbloom.local"

// Guard lets through only what comes from the home network and is meant for this
// computer. There is no login, so everything served here has to be behind it. It
// refuses
//   - an address that is not loopback, private or link-local, whatever a header
//     says about where the request came from;
//   - a Host other than hosts, localhost or an address of those kinds. A site
//     that points its own name at the Pi (DNS rebinding) is stopped by that;
//   - a request from another site's page that would change something.
//
// Without hosts, the name is xbloom.local.
func Guard(h http.Handler, hosts ...string) http.Handler {
	if len(hosts) == 0 {
		hosts = []string{defaultHost}
	}
	crossSite := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, err := netip.ParseAddrPort(r.RemoteAddr)
		switch {
		case err != nil || !local(from.Addr()):
			http.Error(w, "This page is only for the home network.", http.StatusForbidden)
		case !ours(r.Host, hosts):
			http.Error(w, "This page has another address: http://"+hosts[0], http.StatusForbidden)
		case crossSite.Check(r) != nil:
			http.Error(w, "This request came from another site.", http.StatusForbidden)
		default:
			h.ServeHTTP(w, r)
		}
	})
}

func local(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast()
}

// ours reports whether a Host header names this computer. Any port will do.
func ours(host string, names []string) bool {
	if a, err := netip.ParseAddrPort(host); err == nil {
		return local(a.Addr())
	}
	bare := host
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		bare = host[1 : len(host)-1]
	}
	if a, err := netip.ParseAddr(bare); err == nil {
		return local(a)
	}
	name, port, _ := strings.Cut(host, ":")
	if strings.Contains(port, ":") {
		return false
	}
	name = strings.TrimSuffix(name, ".")
	for _, n := range append([]string{"localhost"}, names...) {
		if strings.EqualFold(name, n) {
			return true
		}
	}
	return false
}
