// Package probe is the diagnostic tool behind cmd/probe. It proves the
// Bluetooth link on a computer and records what the machine sends. It cannot
// start a brew. It takes its transport from the caller, so that its tests
// never touch Bluetooth.
package probe

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

const usage = `usage: probe <command> [flags]

  scan          list machines in range
  status        connect, ask the machine to report itself, print for 10 s
  hold          stay connected, reconnecting after drops, and summarise (--for 1h)
  load-example  arm the machine with the example recipe; starts nothing
  cancel        send cancel, to leave the machine disarmed
  mcp-check     serve one dummy MCP tool on a loopback port and list it

The official app must be closed: the machine takes one connection.
No command can start a brew. Output hides the machine's serial number and
Bluetooth address unless --show-private is given.
`

// Deps is the Bluetooth that the commands use.
type Deps struct {
	NewTransport func() link.Transport
	// Scan reports each machine seen until ctx ends.
	Scan func(ctx context.Context, found func(link.Advert)) error

	pace *pace // tests shorten the waits
}

// Run executes one command line and returns the exit code: 0 for success, 1 if
// the command failed, 2 for a command line it does not understand.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, deps Deps) int {
	if len(args) == 0 {
		io.WriteString(stderr, usage)
		return 2
	}
	name := args[0]
	flags := flag.NewFlagSet("probe "+name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var (
		length             time.Duration
		summarize, private bool
	)
	linkFlags := func() {
		flags.BoolVar(&private, "show-private", false, "show the serial number and address; never publish this output")
	}
	switch name {
	case "help", "-h", "-help", "--help":
		io.WriteString(stdout, usage)
		return 0
	case "scan":
		flags.DurationVar(&length, "for", 10*time.Second, "how long to scan")
	case "status", "hold":
		d := 10 * time.Second
		if name == "hold" {
			d = time.Hour
		}
		flags.DurationVar(&length, "for", d, "how long to listen")
		flags.BoolVar(&summarize, "summarize-weights", true, "summarise weight readings instead of printing each")
		linkFlags()
	case "load-example", "cancel":
		linkFlags()
	case "mcp-check":
	default:
		fmt.Fprintf(stderr, "probe: no command %q\n%s", name, usage)
		return 2
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "probe %s: unexpected argument %q\n", name, flags.Arg(0))
		return 2
	}

	switch name {
	case "mcp-check":
		if err := mcpCheck(ctx, stdout); err != nil {
			fmt.Fprintf(stderr, "mcp-check: %v\n", err)
			return 1
		}
		return 0
	case "scan":
		return scan(ctx, length, stdout, deps)
	}

	p := defaultPace
	if deps.pace != nil {
		p = *deps.pace
	}
	s := newSession(deps.NewTransport(), stdout, p)
	s.summarize = summarize
	s.red.off = private
	if private {
		s.logf("--show-private: this output names the machine; do not publish it")
	}
	switch name {
	case "status":
		return s.status(ctx, length)
	case "hold":
		return s.hold(ctx, length)
	case "load-example":
		return s.loadExample(ctx)
	}
	return s.cancel(ctx)
}

func scan(ctx context.Context, d time.Duration, out io.Writer, deps Deps) int {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	red := &redactor{}
	found := 0
	err := deps.Scan(ctx, func(a link.Advert) {
		found++
		// The rest of the name may identify the machine.
		name := "(not XBLOOM)"
		if strings.HasPrefix(a.Name, "XBLOOM") {
			name = "XBLOOM"
		}
		service := "no"
		if a.HasService {
			service = "yes"
		}
		fmt.Fprintf(out, "machine: name %q, signal %d dBm, service advertised: %s\n", name, a.RSSI, service)
	})
	if err != nil {
		fmt.Fprintln(out, red.text("scan: "+err.Error()))
		return 1
	}
	fmt.Fprintf(out, "%d machine(s) found\n", found)
	if found == 0 {
		return 1
	}
	return 0
}
