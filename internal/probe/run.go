// Package probe is the diagnostic tool behind cmd/probe. It proves the
// Bluetooth link on a computer and records what the machine sends. It never
// sends commit or start. It takes its transport from the caller, so that its tests
// never touch Bluetooth.
package probe

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const usage = `usage: probe <command> [flags]

  scan          list machines in range
  status        connect, ask the machine to report itself, print for 10 s
  hold          stay connected, reconnecting after drops, and summarise (--for 1h)
  load-example  arm the machine with the example recipe; starts nothing
  cancel        send cancel, to leave the machine disarmed
  try-read      send one undocumented code, looking for a way to read the dial
                (--code N --machine-empty [--payload 01] [--type 2] [--for 5s])
  mcp-check     serve one dummy MCP tool on a loopback port and list it

The official app must be closed: the machine takes one connection.
No command sends commit or start, though what try-read's code does is unknown.
Output hides the machine's serial number and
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
		wake               bool

		code         int64
		codes        int
		machineEmpty bool
		payload      = "01"
		frameType    int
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
			flags.BoolVar(&wake, "wake", false, "repeat the handshake when the machine rests or sleeps, to see whether it wakes")
		}
		flags.DurationVar(&length, "for", d, "how long to listen")
		flags.BoolVar(&summarize, "summarize-weights", true, "summarise weight readings instead of printing each")
		linkFlags()
	case "load-example", "cancel":
		linkFlags()
	case "try-read":
		flags.Func("code", "the one code to send, 11500 to 11520 except 11510 and 11511", func(v string) (err error) {
			if codes++; codes > 1 {
				return errors.New("one code per run")
			}
			code, err = strconv.ParseInt(v, 0, 64)
			return err
		})
		flags.BoolVar(&machineEmpty, "machine-empty", false, "confirm the machine holds no water and no beans")
		flags.StringVar(&payload, "payload", payload, "payload in hex, at most 16 bytes")
		flags.IntVar(&frameType, "type", int(protocol.TypeDial), "frame type, 1 (command) or 2 (dial)")
		flags.DurationVar(&length, "for", 5*time.Second, "how long to listen after sending")
		summarize = true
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

	var try *attempted
	if name == "try-read" {
		data, err := hex.DecodeString(payload)
		if err == nil {
			err = checkPayload(data)
		}
		switch {
		case !machineEmpty:
			err = errors.New("the effect of this code is unknown: empty the machine of water and beans, stay at it, and pass --machine-empty")
		case codes == 0:
			err = errors.New("--code is required")
		case !readable(code):
			err = fmt.Errorf("code %d is refused: only %d to %d, and never 11510 (writes a preset) or 11511 (switches mode)", code, firstReadCode, lastReadCode)
		case frameType != int(protocol.TypeCommand) && frameType != int(protocol.TypeDial):
			err = errors.New("--type is 1 or 2")
		case length <= 0:
			err = errors.New("--for must be more than zero")
		}
		if err != nil {
			fmt.Fprintf(stderr, "probe try-read: %v\n", err)
			return 2
		}
		try = &attempted{typ: byte(frameType), cmd: uint16(code), payload: data}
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
	s.try = try
	s.red.off = private
	if private {
		s.logf("--show-private: this output names the machine; do not publish it")
	}
	switch name {
	case "status":
		return s.status(ctx, length)
	case "hold":
		return s.hold(ctx, length, wake)
	case "load-example":
		return s.loadExample(ctx)
	case "try-read":
		return s.tryRead(ctx, length)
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
		// Machines are matched on their service; the name need not start so.
		name := "not shown"
		if strings.HasPrefix(a.Name, "XBLOOM") {
			name = `"XBLOOM"`
		}
		service := "no"
		if a.HasService {
			service = "yes"
		}
		fmt.Fprintf(out, "machine: name %s, signal %d dBm, service advertised: %s\n", name, a.RSSI, service)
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
