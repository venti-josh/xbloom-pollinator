// Package app puts the parts of xBloom Pollinator together: the recipes, the
// link to the machine, the core with its rules, and the page and the MCP server
// on one address. It takes the Bluetooth transport from its caller, so that its
// tests never touch Bluetooth.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/mcp"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recorder"
	"github.com/venti-josh/xbloom-pollinator/internal/web"
)

// Config is what the program is started with.
type Config struct {
	Data    string // the folder for the recipes and the state
	Listen  string // the address to serve on, IPv4 only
	Host    string // the name the page is reached by
	Version string
	Clock   link.Clock

	listening func(net.Addr) // for tests
}

// How long each part of stopping may take. Usually all of it is a second or two.
const (
	// coreLimit covers a preset write, which must not be cut in half and takes
	// under a minute at the worst, and a cancel before it.
	coreLimit = 65 * time.Second
	// answerLimit is for the last answers, once the core has let go of them.
	answerLimit = 10 * time.Second
	// recordLimit is for the last write of a brew's record.
	recordLimit = 5 * time.Second
	// linkLimit is how long the link's owner takes at most, by its own limit.
	linkLimit = 45 * time.Second

	// StopLimit is the longest that Run takes to return once its context has
	// ended. TimeoutStopSec in deploy/pollinator.service has to be longer.
	StopLimit = coreLimit + answerLimit + recordLimit + linkLimit
)

// Run serves the page and the agents, and keeps the link to the machine, until
// ctx ends. Then it stops in order and returns nil. It returns an error if a part
// it needs cannot begin or ends by itself, above all link.ErrStuck: the program
// must then exit, to be started again.
//
// Neither the machine, nor Bluetooth, nor a readable state file is needed to
// begin.
func Run(ctx context.Context, c Config, transport link.Transport) error {
	// First, so that a second copy ends here and never touches the rest. Only
	// IPv4: a phone that arrives over a public IPv6 address would be refused.
	listener, err := net.Listen("tcp4", c.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	lib, err := library.Open(filepath.Join(c.Data, "recipes"))
	if err != nil {
		return fmt.Errorf("open the recipes: %w", err)
	}
	owner := link.NewOwner(transport, c.Clock)
	svc, err := openCore(c.Data, lib, owner, c.Clock)
	if err != nil {
		return err
	}
	brews := brewlog.Open(filepath.Join(c.Data, "brews")) // Problem says if it can't be used

	stopping, stop := context.WithCancel(ctx)
	defer stop()
	mux := http.NewServeMux()
	mux.Handle("/", web.New(svc, lib, owner, brews, web.Hosts(c.Host), web.Until(stopping)))
	mux.Handle("/mcp", mcp.Handler(svc, lib, owner, brews, mcp.Until(stopping)))
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]string{"version": c.Version})
	})
	server := web.Server(web.Guard(untilStopping(stopping, mux), c.Host))

	recording, endRecord := context.WithCancel(context.Background())
	defer endRecord()
	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		recorder.Run(recording, svc, owner, brews, c.Clock)
	}()
	go brews.Warm(stopping)
	linkCtx, letGo := context.WithCancel(context.Background())
	defer letGo()
	linked := make(chan error, 1)
	go func() { linked <- owner.Run(linkCtx) }()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	slog.Info("started", "version", c.Version)
	if c.listening != nil {
		c.listening(listener.Addr())
	}

	var failed error
	linkOver := false
	select {
	case <-ctx.Done():
	case err := <-served:
		failed = fmt.Errorf("serve: %w", err)
	case err := <-linked:
		linkOver = true
		if failed = err; err == nil {
			failed = errors.New("the link to the machine ended by itself")
		}
	}

	slog.Info("stopping")
	stop()
	// From here no new connection is taken, and a new request on an old one is
	// refused. The answers that are being waited for come when the core ends what
	// they wait for.
	answering, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	answered := make(chan error, 1)
	go func() { answered <- server.Shutdown(answering) }()

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		disarm(svc, owner)
		svc.Close()
	}()
	if !within(c.Clock, coreLimit, closed) {
		failed = errors.Join(failed, errors.New("the core did not finish in time"))
	}
	quiet := make(chan struct{})
	go func() {
		defer close(quiet)
		<-answered
	}()
	if !within(c.Clock, answerLimit, quiet) {
		slog.Warn("someone did not take their answer in time")
		giveUp()
		server.Close()
		<-quiet
	}
	endRecord()
	if !within(c.Clock, recordLimit, recorded) {
		slog.Warn("the record of a brew could not be saved in time")
	}
	// Last, because the core needs the link to cancel a brew.
	letGo()
	if !linkOver {
		failed = errors.Join(failed, <-linked)
	}
	slog.Info("stopped")
	return failed
}

// within waits for done, and reports false if that takes longer than limit.
func within(clock link.Clock, limit time.Duration, done <-chan struct{}) bool {
	t := clock.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C():
		return false
	}
}

// untilStopping refuses requests once ctx has ended. Connections that are open
// could bring new ones while the core still finishes.
func untilStopping(ctx context.Context, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctx.Err() != nil {
			w.Header().Set("Connection", "close")
			http.Error(w, "The Pi is stopping this service. If the machine is brewing, stop it at the machine.", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// disarm cancels what the machine has loaded or is counting down to, because
// nobody can cancel it from the page once this program has gone. Service.Close
// ends a brew that has not sent its recipe yet. Once a recipe is on its way
// Cancel is better: it also covers one left from an earlier brew, and tries again
// if the first came while the machine was arming.
//
// A brew that pours is left alone: it was asked for, someone's cup is under it,
// and the machine ends it by itself. That goes for one that lost its link as well,
// although the machine may say since that it rests.
func disarm(svc *core.Service, owner *link.Owner) {
	// In this order: a brew that begins to pour meanwhile is seen by the last.
	loaded := svc.MayBeLoaded()
	_, pouring := svc.MayBePouring()
	st := owner.Status()
	if st.Link != link.Connected {
		if loaded {
			slog.Warn("a recipe may still be loaded, and the machine cannot be reached: check it")
		} else if pouring {
			slog.Warn("the link was lost during a brew, which may still be pouring: check the machine")
		}
		return
	}
	switch st.Machine.State {
	case protocol.Brewing, protocol.Paused:
		slog.Info("the machine is brewing, and goes on")
		return
	case protocol.Armed, protocol.AwaitingConfirm:
	default:
		if !loaded {
			if pouring {
				slog.Info("the machine may still be brewing after a lost link, and goes on")
			}
			return
		}
	}
	if err := svc.Cancel(context.Background()); err != nil {
		slog.Warn("could not make sure that no recipe is loaded: check the machine", "reason", err)
		return
	}
	slog.Info("cancelled what was loaded on the machine")
}

var (
	// An IPv4 address, with a port or without, or a Bluetooth address, also as
	// BlueZ writes it in a path.
	addresses = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b(?::\d+)?|(?i:(?:[0-9a-f]{2}[:_-]){5}[0-9a-f]{2})`)
	quoted    = regexp.MustCompile(`"[^"]*"`)
)

// NewLogger returns the log of the program: no times, which the journal adds, no
// addresses, and no names of recipes in the reasons that the core gives.
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(discreet{w}, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			switch {
			case a.Key == slog.TimeKey && len(groups) == 0:
				return slog.Attr{}
			case a.Key == "reason":
				return slog.String(a.Key, quoted.ReplaceAllString(a.Value.String(), "(name)"))
			}
			return a
		},
	}))
}

// discreet hides addresses. The handler writes one record at a time.
type discreet struct{ w io.Writer }

func (d discreet) Write(line []byte) (int, error) {
	if _, err := d.w.Write(addresses.ReplaceAll(line, []byte("(address)"))); err != nil {
		return 0, err
	}
	return len(line), nil
}
