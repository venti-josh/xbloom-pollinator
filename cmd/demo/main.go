// Command demo serves the page with a pretend machine and made-up recipes, to
// look at it without a coffee machine. It listens on this computer only, keeps
// nothing, and never touches Bluetooth.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
	"github.com/venti-josh/xbloom-pollinator/internal/recorder"
	"github.com/venti-josh/xbloom-pollinator/internal/web"
)

var states = []string{"ready", "off", "released", "armed", "brewing", "agent", "unknown-state", "inferred", "slow", "no-water", "stale-dial", "unknown-dial", "empty", "damaged", "unconfirmed", "stuck", "deleted", "dropped", "resting", "asleep"}

func main() {
	port := flag.Int("port", 8080, "the port on 127.0.0.1")
	state := flag.String("state", "ready", "what to begin with: "+strings.Join(states, ", "))
	brew := flag.Duration("brew", time.Minute, "how long a brew takes")
	shared := flag.String("import", "", "a file with a reply of xBloom's, for every import instead of asking xBloom")
	flag.Parse()
	if !slices.Contains(states, *state) {
		log.Fatalf("there is no state %q", *state)
	}
	if err := run(*port, *state, *brew, *shared); err != nil {
		log.Fatal(err)
	}
}

func run(port int, state string, brewTime time.Duration, shared string) error {
	stop, stopped := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopped()
	dir, err := os.MkdirTemp("", "pollinator-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	recipes, statePath := filepath.Join(dir, "recipes"), filepath.Join(dir, "state", "state.json")
	if err := fill(recipes, statePath, state); err != nil {
		return err
	}

	clock := link.SystemClock()
	machine := fakemachine.New(clock, log.Printf)
	machine.StartInAuto()
	machine.Set(func(b *fakemachine.Behavior) {
		b.BrewTime = brewTime
		b.Nap = 5 * time.Minute
		b.NoWater = state == "no-water"
		b.SwallowCommit = state == "slow"
		b.NoStateReport = state == "unknown-state" || state == "inferred"
		b.ShortAck = state == "unknown-state"
	})
	if state == "off" {
		machine.PowerOff()
	}

	lib, err := library.Open(recipes)
	if err != nil {
		return err
	}
	var transport link.Transport = machine
	if state == "stuck" {
		transport = hung{machine}
	}
	owner := link.NewOwner(transport, clock)
	svc, err := core.New(lib, owner, statePath, clock)
	if err != nil {
		return err
	}
	brews := brewlog.Open(filepath.Join(dir, "brews"))
	if state != "empty" {
		if err := brewed(brews, lib, clock.Now()); err != nil {
			return err
		}
	}
	running, end := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go recorder.Run(running, svc, owner, brews, clock)
	go machine.Run(running)
	go func() { owner.Run(running); close(ended) }()
	defer func() { svc.Close(); end(); <-ended }()

	if err := begin(stop, machine, owner, svc, lib, state); err != nil {
		return fmt.Errorf("could not begin with %q: %w", state, err)
	}

	options := []web.Option{web.Until(stop)}
	if shared != "" {
		options = append(options, web.ImportClient(&http.Client{Transport: reply(shared)}))
	}
	server := web.Server(web.New(svc, lib, owner, brews, options...))
	server.Addr = fmt.Sprintf("127.0.0.1:%d", port)
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	fmt.Printf("http://%s (%s)\n", server.Addr, state)
	select {
	case err := <-failed:
		return err
	case <-stop.Done():
	}
	limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return server.Shutdown(limit)
}

// begin brings the machine and the dials to where the demo starts.
func begin(ctx context.Context, m *fakemachine.Machine, o *link.Owner, svc *core.Service, lib *library.Library, state string) error {
	if state == "off" || state == "empty" {
		return nil
	}
	if state == "stuck" {
		return until(ctx, time.Minute, func() bool { return o.Status().Note == link.NoteStuck })
	}
	if err := connected(ctx, o); err != nil {
		return err
	}
	switch state {
	case "ready", "no-water", "slow", "stale-dial", "brewing", "agent", "unconfirmed", "deleted", "dropped", "resting", "asleep":
		if err := svc.PutOnDial(ctx, [3]string{"morning-v60", "ethiopia-light", "decaf-evening"}, "owner"); err != nil {
			return err
		}
	}
	switch state {
	case "released":
		return svc.Release()
	case "armed":
		m.SetState(0x1F)
	case "resting":
		m.Rest()
	case "asleep":
		m.Sleep()
	case "inferred":
		m.SetState(0x1F)
		m.DropLink()
		return connected(ctx, o)
	case "stale-dial":
		m.DropAfter(3)
		if err := svc.PutOnDial(ctx, [3]string{}, "owner"); !errors.Is(err, core.ErrPresetsNotSaved) {
			return fmt.Errorf("the dials are not stale: %w", err)
		}
		m.PowerOff()
		m.PowerOn()
		return connected(ctx, o)
	case "deleted":
		for _, id := range []string{"ethiopia-light", "small-cup", "shop-ground"} {
			if err := lib.Delete(id, "owner"); err != nil {
				return err
			}
		}
	case "unconfirmed": // the machine goes silent, and last said that it rests
		m.Set(func(b *fakemachine.Behavior) { b.Mute = true })
		token, err := svc.BrewToken("morning-v60")
		if err != nil {
			return err
		}
		brewed := make(chan struct{})
		go func() { svc.Brew(ctx, "morning-v60", token, true, "owner"); close(brewed) }()
		defer func() { <-brewed }()
		if err := until(ctx, 20*time.Second, svc.MayBeLoaded); err != nil {
			return err
		}
		if err := svc.Cancel(ctx); !errors.Is(err, core.ErrCancelUnconfirmed) {
			return fmt.Errorf("the cancel was confirmed: %w", err)
		}
	case "brewing", "agent", "dropped":
		author := map[string]string{"agent": "agent:kitchen-helper"}[state]
		if author == "" {
			author = "owner"
		}
		token, err := svc.BrewToken("morning-v60")
		if err != nil {
			return err
		}
		if err := svc.Brew(ctx, "morning-v60", token, true, author); err != nil || state != "dropped" {
			return err
		}
		// The link is lost in mid-brew, and the machine then says that it rests.
		m.DropLink()
		m.SetState(0x41)
		return connected(ctx, o)
	}
	return nil
}

// hung is a Bluetooth stack that never comes back from a call.
type hung struct{ *fakemachine.Machine }

func (hung) Write(context.Context, []byte) error { select {} }

func until(ctx context.Context, limit time.Duration, done func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func connected(ctx context.Context, o *link.Owner) error {
	if err := until(ctx, 20*time.Second, func() bool { return o.Status().Link == link.Connected }); err != nil {
		return err
	}
	select { // the machine's own first words
	case <-ctx.Done():
	case <-time.After(2500 * time.Millisecond):
	}
	return nil
}

// fill makes up a library.
func fill(recipes, statePath, state string) error {
	if err := os.MkdirAll(recipes, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		return err
	}
	if state == "empty" {
		return nil
	}
	pour := func(ml, temp int, pattern string, agitate bool, pause int, flow float64) recipe.Pour {
		return recipe.Pour{VolumeML: ml, TempC: temp, Pattern: pattern, Agitate: agitate, PauseS: pause, FlowRate: flow}
	}
	files := map[string][]byte{}
	for id, r := range map[string]recipe.Recipe{
		"morning-v60":    {Name: "Morning V60", DoseG: 15, Grind: 58, RPM: 120, Pours: []recipe.Pour{pour(45, 93, "spiral", true, 30, 3), pour(105, 92, "spiral", false, 15, 3.2), pour(90, 90, "ring", false, 0, 3.2)}},
		"ethiopia-light": {Name: "Ethiopia, light roast", Notes: "Finer than the others. Good with soft water.", DoseG: 18, Grind: 52, RPM: 100, Pours: []recipe.Pour{{VolumeML: 54, TempC: 95, Pattern: "spiral", AgitateBefore: true, PauseS: 40, FlowRate: 3}, pour(120, 94, "spiral", false, 20, 3.5), pour(114, 93, "center", false, 0, 3.5)}},
		"decaf-evening":  {Name: "Decaf for the evening", DoseG: 12, Grind: 60, RPM: 90, Pours: []recipe.Pour{pour(36, 90, "spiral", false, 30, 3), pour(144, 88, "ring", false, 0, 3)}},
		"small-cup":      {Name: "Small cup", DoseG: 8, Grind: 48, RPM: 80, Cup: recipe.OtherCup, Pours: []recipe.Pour{pour(24, 93, "center", false, 25, 3), pour(96, 92, "spiral", false, 0, 3)}},
		"iced-matcha":    {Name: "Matcha", DoseG: 4, Grind: 0, RPM: 120, Cup: recipe.OtherCup, Pours: []recipe.Pour{pour(60, 80, "spiral", true, 5, 3.5)}, Bypass: recipe.Bypass{VolumeML: 20, TempC: 80}},
		"shop-ground":    {Name: "Ground at the shop, for guests who like it strong and a little bitter", DoseG: 16, Grind: 0, RPM: 60, Pours: []recipe.Pour{pour(48, 92, "spiral", true, 30, 3), pour(160, 90, "spiral", false, 0, 3)}},
	} {
		files[id] = r.YAML()
	}
	if state == "damaged" {
		folder := filepath.Join(filepath.Dir(recipes), "brews")
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(folder, "2026-01-03-081500.json"), []byte("{"), 0o600); err != nil {
			return err
		}
		files["old-notes"] = []byte("name: Old notes\npours: [\n")
		files["too-strong"] = bytes.Replace(files["morning-v60"], []byte("dose: 15"), []byte("dose: 40"), 1)
		if err := os.WriteFile(statePath, []byte("{"), 0o600); err != nil {
			return err
		}
	}
	for id, data := range files {
		if err := os.WriteFile(filepath.Join(recipes, id+".yaml"), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// reply answers every request with a file.
type reply string

func (f reply) RoundTrip(*http.Request) (*http.Response, error) {
	data, err := os.ReadFile(string(f))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}
