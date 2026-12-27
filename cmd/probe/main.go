// Command probe is a diagnostic tool for the Bluetooth link to the machine.
// Run it with --help. It cannot start a brew.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/venti-josh/xbloom-pollinator/internal/link/ble"
	"github.com/venti-josh/xbloom-pollinator/internal/probe"
)

func main() {
	// A dropped SSH session must not kill the program before it disconnects:
	// BlueZ would keep the machine's one connection.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	// The first Ctrl-C ends the command tidily; a second one kills it.
	context.AfterFunc(ctx, stop)
	os.Exit(probe.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, probe.Deps{
		NewTransport: ble.NewBLE,
		Scan:         ble.Scan,
	}))
}
