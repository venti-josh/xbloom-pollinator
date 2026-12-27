package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

const (
	// maxStreams is how many pages can be live at once. One more asks for the
	// status every few seconds instead.
	maxStreams = 16

	streamTick   = time.Second            // weights, and what has no feed of its own
	streamSettle = 100 * time.Millisecond // changes come in bursts
	streamPulse  = 10 * time.Second       // a page that hears nothing for longer takes the Pi for lost
	streamWrite  = 10 * time.Second       // a phone that has gone away
)

// events streams the status, as /api/status gives it, whenever it changes and
// every streamPulse.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		http.Error(w, "Too many pages are open.", http.StatusServiceUnavailable)
		return
	}
	if s.until.Err() != nil {
		http.Error(w, "The service is shutting down.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.until, cancel)()

	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	var last []byte
	var sent time.Time
	follow(ctx, s.owner.Subscribe, func() error {
		data, err := json.Marshal(s.look().view())
		if err != nil || bytes.Equal(data, last) && time.Since(sent) < streamPulse {
			return err
		}
		last, sent = data, time.Now()
		out.SetWriteDeadline(sent.Add(streamWrite))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		return out.Flush()
	})
}

// follow calls send at once, soon after each change of the status, and every
// streamTick, until ctx ends or send fails. A subscription that is cut off is
// taken out again; if that is because the link's owner has stopped, the ticks go
// on.
func follow(ctx context.Context, subscribe func() (<-chan link.Status, func()), send func() error) {
	if send() != nil {
		return
	}
	tick := time.NewTicker(streamTick)
	defer tick.Stop()
	var known link.Status
	for {
		updates, unsubscribe := subscribe()
		var due <-chan time.Time
		for open := true; open; {
			now := false
			select {
			case <-ctx.Done():
			case <-tick.C:
				now = true
			case <-due:
				now, due = true, nil
			case st, more := <-updates:
				st.Machine.WaterG, st.Machine.CoffeeG = 0, 0
				if open = more; open && st != known && due == nil {
					due = time.After(streamSettle)
				}
				if open {
					known = st
				}
			}
			if ctx.Err() != nil || now && send() != nil {
				unsubscribe()
				return
			}
		}
		unsubscribe()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if send() != nil {
			return
		}
	}
}
