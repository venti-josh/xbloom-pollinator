// Package link is the Bluetooth connection to the machine. This package holds
// the interface and what any implementation shares; package link/ble is the
// real one. They are apart because the Bluetooth library starts CoreBluetooth
// on macOS as soon as a program that imports it starts, which asks the user for
// permission, so nothing that runs in tests may import it.
package link

import (
	"context"
	"errors"
)

// ErrNotConnected is returned by Write when there is no connection.
var ErrNotConnected = errors.New("link: not connected")

var (
	// ErrBusy is returned by Connect when its context ended while an earlier
	// attempt or teardown was still running.
	ErrBusy = errors.New("link: an earlier connection attempt or teardown has not finished")
	// ErrNotFound is wrapped by Connect when no machine was seen.
	ErrNotFound = errors.New("link: machine not found")
	// ErrDisconnected is returned by a Connect that Disconnect overtook.
	ErrDisconnected = errors.New("link: disconnected while connecting")
	// ErrTeardownTimeout is returned by Disconnect when the Bluetooth stack did
	// not finish in time, so the machine may still be connected.
	ErrTeardownTimeout = errors.New("link: disconnection did not finish; the machine may still be connected")
)

// Transport is the one connection to the machine.
type Transport interface {
	// Connect finds the machine, connects and subscribes to its
	// notifications. It sends nothing. It gives up when ctx ends, and may be
	// called again after a failure or a disconnection.
	Connect(ctx context.Context) error
	// Write sends one frame as a write without response: success means the
	// frame was handed to the Bluetooth stack, not that the machine got it. If
	// ctx has already ended it sends nothing. After an error the frame counts as
	// not sent.
	Write(ctx context.Context, b []byte) error
	// Notifications returns the current connection's packets; one packet may
	// hold several frames (protocol.Split). Each connection has a new channel,
	// valid once Connect has returned and closed when the connection ends. A
	// reader that falls behind loses packets.
	Notifications() <-chan []byte
	// Disconnect ends the connection, if there is one. After an error the
	// machine may still be connected, and calling it again tries again.
	Disconnect() error
}

// Advert is a machine seen while scanning. It carries no address.
type Advert struct {
	Name       string
	RSSI       int16
	HasService bool // the advertisement lists the machine's service
}
