// Command probe is a diagnostic tool for the Bluetooth link to the machine.
// Run it with --help. It cannot start a brew.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"xbloom/internal/link/ble"
	"xbloom/internal/probe"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// The first Ctrl-C ends the command tidily; a second one kills it.
	context.AfterFunc(ctx, stop)
	os.Exit(probe.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, probe.Deps{
		NewTransport: ble.NewBLE,
		Scan:         ble.Scan,
	}))
}
