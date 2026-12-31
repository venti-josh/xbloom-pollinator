package mcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venti-josh/xbloom-pollinator/internal/brewlog"
	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/fakemachine"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
	"github.com/venti-josh/xbloom-pollinator/internal/recipe"
)

// Command codes, from docs/protocol.md.
const (
	cmdGrinder = 0x1FA8
	cmdCommit  = 0x1F42
	cmdStart   = 0x9E46
	cmdCancel  = 0x9E47
	cmdPreset  = 0x2CF6
)

var began = time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)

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
	lib   *library.Library
	svc   *core.Service
	log   *brewlog.Store
	s     *server
	end   context.CancelFunc // what Until was given
}

// kitchen runs test with a machine that is on and connected, and agents allowed
// to brew, in a synctest bubble, which fails if a goroutine is left over.
func kitchen(t *testing.T, test func(r *rig), options ...Option) {
	t.Helper()
	offline(t, func(r *rig) {
		r.allow(true)
		r.connect()
		test(r)
	}, options...)
}

// offline is kitchen before the machine is reached, with the settings of a new
// installation.
func offline(t *testing.T, test func(r *rig), options ...Option) {
	t.Helper()
	dir := t.TempDir()
	recipes := filepath.Join(dir, "recipes")
	must(t, os.Mkdir(recipes, 0o755))
	for _, name := range []string{"one", "two", "three", "four"} {
		must(t, os.WriteFile(filepath.Join(recipes, name+".yaml"), testRecipe(name).YAML(), 0o600))
	}
	synctest.Test(t, func(t *testing.T) {
		r := &rig{T: t, dir: recipes}
		r.clock = fakemachine.NewClock(began, synctest.Wait)
		r.m = fakemachine.New(r.clock, t.Errorf)
		r.m.StartInAuto()
		r.o = link.NewOwner(r.m, r.clock)
		var err error
		r.lib, err = library.Open(recipes)
		must(t, err)
		r.svc, err = core.New(r.lib, r.o, filepath.Join(dir, "state.json"), r.clock)
		must(t, err)
		var until context.Context
		until, r.end = context.WithCancel(context.Background())
		r.log = brewlog.Open(filepath.Join(dir, "brews"))
		r.s = newServer(r.svc, r.lib, r.o, r.log, append(options, Until(until), func(s *server) { s.now = r.clock.Now })...)

		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { r.o.Run(ctx); close(ended) }()
		defer func() {
			r.end()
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

func (r *rig) connect() {
	r.Helper()
	r.clock.Advance(3 * time.Second)
	if st := r.o.Status(); st.Link != link.Connected {
		r.Fatalf("link = %v", st.Link)
	}
}

func (r *rig) allow(on bool) {
	r.Helper()
	must(r.T, r.svc.SetSettings(core.Settings{AgentStartEnabled: on, ReleaseHours: 1}))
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

// play brings the machine to life for as long as test runs.
func (r *rig) play(test func()) {
	ctx, cancel := context.WithCancel(context.Background())
	played := make(chan struct{})
	go func() { r.m.Run(ctx); close(played) }()
	defer func() { cancel(); <-played }()
	synctest.Wait()
	test()
}

// setState has the machine report a state, and waits until that is known.
func (r *rig) setState(code byte) {
	synctest.Wait()
	r.m.SetState(code)
	synctest.Wait()
}

func (r *rig) codes(from int) []uint16 {
	synctest.Wait()
	var list []uint16
	for _, f := range r.m.Frames()[from:] {
		d, err := protocol.Decode(f.Frame)
		must(r.T, err)
		list = append(list, d.Cmd)
	}
	return list
}

// wantBrews checks how often the machine was told to brew, and did.
func (r *rig) wantBrews(want int) {
	r.Helper()
	commits := 0
	for _, c := range r.codes(0) {
		if c == cmdCommit {
			commits++
		}
	}
	if commits != want || r.m.Starts() != want {
		r.Fatalf("machine received %d commits and began %d brews, want %d", commits, r.m.Starts(), want)
	}
}

// silent checks that the machine receives nothing during f.
func (r *rig) silent(f func()) {
	r.Helper()
	synctest.Wait()
	before := len(r.m.Frames())
	f()
	if sent := r.codes(before); len(sent) > 0 {
		r.Errorf("the machine received %#04x", sent)
	}
}

func (r *rig) revision(id string) string {
	r.Helper()
	e, err := r.lib.Get(id)
	must(r.T, err)
	return e.Revision
}

// edit changes a recipe as the owner.
func (r *rig) edit(id string) {
	r.Helper()
	e, err := r.lib.Get(id)
	must(r.T, err)
	e.Recipe.Grind++
	_, err = r.lib.Save(e.Recipe, "owner")
	must(r.T, err)
}

type args = map[string]any

// brewArgs are those of a start_brew that is in order.
func (r *rig) brewArgs(id string) args {
	r.Helper()
	return args{"recipe_id": id, "revision": r.revision(id), "person_confirmed_cup_and_water": true}
}

type agent struct {
	r *rig
	*sdk.ClientSession
}

// agent connects a client in memory, which looks at the machine as it is told to
// do first. It has to be closed.
func (r *rig) agent(name string) *agent {
	r.Helper()
	a := r.stranger(name)
	a.status()
	return a
}

// stranger is agent without the look.
func (r *rig) stranger(name string) *agent {
	r.Helper()
	near, far := sdk.NewInMemoryTransports()
	_, err := r.s.mcp.Connect(context.Background(), far, nil)
	must(r.T, err)
	c, err := sdk.NewClient(&sdk.Implementation{Name: name, Version: "1"}, nil).Connect(context.Background(), near, nil)
	must(r.T, err)
	return &agent{r, c}
}

type reply struct {
	r      *rig
	tool   string
	result *sdk.CallToolResult
	err    error
	done   chan struct{}
	leave  context.CancelFunc
}

func (a *agent) begin(tool string, in args) *reply {
	ctx, cancel := context.WithCancel(context.Background())
	p := &reply{r: a.r, tool: tool, done: make(chan struct{}), leave: cancel}
	go func() {
		p.result, p.err = a.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: in})
		cancel()
		close(p.done)
	}()
	synctest.Wait()
	return p
}

func (p *reply) running() bool {
	synctest.Wait()
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// wait moves the clock on until the call is answered, by a result.
func (p *reply) wait() *reply {
	p.r.Helper()
	p.r.until(p.done)
	if p.err != nil {
		p.r.Fatalf("%s: protocol error: %v", p.tool, p.err)
	}
	return p
}

func (p *reply) texts() []string {
	var list []string
	for _, c := range p.result.Content {
		list = append(list, c.(*sdk.TextContent).Text)
	}
	return list
}

// ok waits for a success and reads it into out, from the structure. The text has
// to say the same.
func (p *reply) ok(out any) {
	p.r.Helper()
	p.wait()
	if p.result.IsError {
		p.r.Fatalf("%s failed: %q", p.tool, p.texts())
	}
	data, err := json.Marshal(p.result.StructuredContent)
	must(p.r.T, err)
	if out != nil {
		must(p.r.T, json.Unmarshal(data, out))
	}
	var a, b any
	must(p.r.T, json.Unmarshal(data, &a))
	must(p.r.T, json.Unmarshal([]byte(p.texts()[0]), &b))
	x, _ := json.Marshal(a)
	if y, _ := json.Marshal(b); string(x) != string(y) {
		p.r.Errorf("%s: structure %s and text %s differ", p.tool, x, y)
	}
}

// fails waits for an error whose first text is a sentence, exactly as given
// unless that is "". It returns all texts.
func (p *reply) fails(sentence string) []string {
	p.r.Helper()
	p.wait()
	if !p.result.IsError {
		p.r.Fatalf("%s succeeded: %q", p.tool, p.texts())
	}
	if p.result.StructuredContent != nil {
		p.r.Errorf("%s: an error has a structure, which can't match the schema", p.tool)
	}
	if got := p.texts()[0]; sentence != "" && got != sentence {
		p.r.Errorf("%s: %q, want %q", p.tool, got, sentence)
	}
	return p.texts()
}

func (a *agent) call(tool string, in args) *reply {
	a.r.Helper()
	return a.begin(tool, in).wait()
}

func (a *agent) status() statusOut {
	a.r.Helper()
	var st statusOut
	a.call("machine_status", nil).ok(&st)
	return st
}

func (r *rig) wantIn(text string, want ...string) {
	r.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			r.Errorf("%q does not say %q", text, w)
		}
	}
}

// stages are the two moments in a start at which nothing pours yet: the recipe is
// on its way, and the machine is counting down, waiting for start.
var stages = map[string]struct {
	waits   bool
	last    uint16 // the frame that has just been sent
	commits int
}{
	"loading":       {false, cmdGrinder, 0},
	"counting down": {true, cmdCommit, 1},
}

// reach begins a start_brew and stops the clock at a stage of it.
func (r *rig) reach(stage string, a *agent) *reply {
	r.Helper()
	r.m.Set(func(b *fakemachine.Behavior) { b.CommitWaits = stages[stage].waits })
	p := a.begin("start_brew", r.brewArgs("one"))
	for !slices.Contains(r.codes(0), stages[stage].last) && p.running() {
		r.clock.Advance(10 * time.Millisecond)
	}
	if !p.running() {
		r.Fatalf("start_brew has returned: %q", p.texts())
	}
	return p
}

// wantStopped checks that nothing brewed, and that the machine was told to
// cancel last.
func (r *rig) wantStopped(stage string) {
	r.Helper()
	sent := r.codes(0)
	commits := 0
	for _, c := range sent {
		if c == cmdCommit {
			commits++
		}
	}
	if commits != stages[stage].commits || r.m.Starts() != 0 || slices.Contains(sent, cmdStart) || sent[len(sent)-1] != cmdCancel {
		r.Errorf("%d brews began, sent %#04x", r.m.Starts(), sent)
	}
}
