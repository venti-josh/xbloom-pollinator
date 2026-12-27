// Command pollinator holds the Bluetooth link to an xBloom Studio coffee machine
// and serves a page and an MCP server for it on the home network. It is made to
// run under systemd: see deploy/pollinator.service. To look at the page without a
// machine, run cmd/demo.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/venti-josh/xbloom-pollinator/internal/app"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/link/ble"
)

// version is set by the build: go build -ldflags "-X main.version=...".
var version = "dev"

func main() {
	config := app.Config{Version: version, Clock: link.SystemClock()}
	flag.StringVar(&config.Data, "data", "/var/lib/pollinator", "the `folder` for the recipes and the settings")
	flag.StringVar(&config.Listen, "listen", ":80", "the `address` to serve on, over IPv4")
	flag.StringVar(&config.Host, "host", "xbloom.local", "the `name` this computer is reached by; an address on the home network always works")
	show := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "pollinator: unexpected argument %q\n", flag.Arg(0))
		os.Exit(2)
	}
	if *show {
		fmt.Println(version)
		return
	}

	slog.SetDefault(app.NewLogger(os.Stdout)) // package log goes there too
	// Whoever reads the log may go away. The program has to go on, or BlueZ would
	// keep the machine's one connection.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	// The first signal stops the program in order; a second one kills it.
	context.AfterFunc(ctx, stop)
	if err := app.Run(ctx, config, ble.NewBLE()); err != nil {
		slog.Error("ended", "reason", err)
		os.Exit(1)
	}
}
