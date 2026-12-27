// Package ble is the Bluetooth transport: BlueZ on Linux and CoreBluetooth on
// macOS, through tinygo.org/x/bluetooth.
//
// On macOS that library starts CoreBluetooth when the program starts, so only
// main packages that mean to use Bluetooth may import this one.
package ble

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tinygo.org/x/bluetooth"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const (
	namePrefix = "XBLOOM"
	// BlueZ does not tell a central that the other side has gone, so both
	// systems are asked this often.
	pollEvery = 500 * time.Millisecond
	// The header an ATT write without response takes from the MTU.
	attHeader = 3
)

var (
	adapter  = bluetooth.DefaultAdapter
	enableMu sync.Mutex
	enabled  bool
)

func enable() error {
	enableMu.Lock()
	defer enableMu.Unlock()
	if enabled {
		return nil
	}
	if err := adapter.Enable(); err != nil {
		return fmt.Errorf("ble: enable Bluetooth: %w", err)
	}
	enabled = true
	return nil
}

// Scan reports each machine in range once, until ctx ends.
func Scan(ctx context.Context, found func(link.Advert)) error {
	if err := enable(); err != nil {
		return err
	}
	seen := map[string]bool{}
	err := scan(ctx, func(r bluetooth.ScanResult) bool {
		if a := r.Address.String(); !seen[a] {
			seen[a] = true
			found(link.Advert{Name: r.LocalName(), RSSI: r.RSSI, HasService: r.HasServiceUUID(uuid(protocol.ServiceUUID))})
		}
		return false
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// scan passes machines to on until it returns true or ctx ends.
func scan(ctx context.Context, on func(bluetooth.ScanResult) bool) error {
	service := uuid(protocol.ServiceUUID)
	results := make(chan bluetooth.ScanResult, 16)
	done := make(chan error, 1)
	go func() {
		done <- adapter.Scan(func(_ *bluetooth.Adapter, r bluetooth.ScanResult) {
			if r.HasServiceUUID(service) || strings.HasPrefix(r.LocalName(), namePrefix) {
				select {
				case results <- r:
				default: // it will be seen again
				}
			}
		})
	}()
	// Only this goroutine stops the scan, and it retries because the scan may
	// not have begun yet.
	stop := func() {
		for adapter.StopScan() != nil {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		<-done
	}
	for {
		select {
		case r := <-results:
			if on(r) {
				stop()
				return nil
			}
		case err := <-done:
			if err == nil {
				err = errors.New("the scan stopped by itself")
			}
			return fmt.Errorf("ble: scan: %w", err)
		case <-ctx.Done():
			stop()
			return ctx.Err()
		}
	}
}

// uuid parses one of the protocol package's constants.
func uuid(s string) bluetooth.UUID {
	u, err := bluetooth.ParseUUID(s)
	if err != nil {
		panic(err)
	}
	return u
}

type conn struct {
	device        bluetooth.Device
	write, notify bluetooth.DeviceCharacteristic
	stream        *link.Stream
	subscribed    bool
	stop          chan struct{}
	once          sync.Once
	closeErr      error
}

func (c *conn) close() error {
	c.once.Do(func() {
		close(c.stop)
		if c.stream != nil {
			c.stream.Close()
		}
		// BlueZ keeps a watcher per subscription until it is turned off.
		// CoreBluetooth drops it with the connection, and would wait 10 s for
		// an answer from a machine that has gone.
		if c.subscribed && runtime.GOOS != "darwin" {
			c.notify.EnableNotifications(nil)
		}
		c.closeErr = c.device.Disconnect()
	})
	return c.closeErr
}

// Transport is the machine over Bluetooth. It implements link.Transport.
type Transport struct {
	busy    chan struct{} // held by the one connection attempt
	writeMu sync.Mutex
	dropped atomic.Uint64

	mu     sync.Mutex
	conn   *conn
	stream *link.Stream // of the latest connection
	known  *bluetooth.Address
	direct bool // whether to try the known address before scanning
}

var _ link.Transport = (*Transport)(nil)

// NewBLE returns a *Transport, which also has Dropped, WriteLimit and
// PrivateAddress. It does nothing until Connect.
func NewBLE() link.Transport { return &Transport{busy: make(chan struct{}, 1)} }

func (t *Transport) current() *conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conn
}

// Connect implements link.Transport. The library's calls cannot be cancelled,
// so when ctx ends the attempt is left to finish and then undone; the next
// Connect waits for that.
func (t *Transport) Connect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case t.busy <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("ble: an earlier attempt has not finished: %w", ctx.Err())
	}
	if t.current() != nil {
		<-t.busy
		return nil
	}

	type result struct {
		c   *conn
		err error
	}
	done := make(chan result)
	go func() {
		c, err := t.attempt(ctx)
		select {
		case done <- result{c, err}: // the caller takes over, busy included
		case <-ctx.Done():
			if c != nil {
				c.close()
			}
			<-t.busy
		}
	}()
	select {
	case r := <-done:
		defer func() { <-t.busy }()
		if r.err != nil {
			return r.err
		}
		t.mu.Lock()
		t.conn, t.stream = r.c, r.c.stream
		t.mu.Unlock()
		go t.watch(r.c)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// attempt connects to the address used last, or scans for the machine. After a
// failure by address the next attempt scans, and the one after tries the
// address again.
func (t *Transport) attempt(ctx context.Context) (*conn, error) {
	if err := enable(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	known, direct := t.known, t.direct
	t.direct = false
	t.mu.Unlock()

	if known != nil && direct {
		c, err := t.dial(ctx, *known)
		if err == nil {
			t.remember(*known)
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
	}
	var address bluetooth.Address
	err := scan(ctx, func(r bluetooth.ScanResult) bool {
		address = r.Address
		return true
	})
	if err != nil {
		t.mu.Lock()
		t.direct = true
		t.mu.Unlock()
		return nil, fmt.Errorf("ble: machine not found: %w", err)
	}
	c, err := t.dial(ctx, address)
	if err == nil {
		t.remember(address)
	}
	return c, err
}

func (t *Transport) remember(a bluetooth.Address) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.known, t.direct = &a, true
}

// dial connects and subscribes. On error nothing is left connected.
func (t *Transport) dial(ctx context.Context, address bluetooth.Address) (_ *conn, err error) {
	device, err := adapter.Connect(address, bluetooth.ConnectionParams{})
	if err != nil {
		return nil, fmt.Errorf("ble: connect: %w", err)
	}
	// On macOS a refused connection can come back as no device and no error.
	if device == (bluetooth.Device{}) {
		return nil, errors.New("ble: connect: refused")
	}
	c := &conn{device: device, stop: make(chan struct{})}
	defer func() {
		if err != nil {
			c.close()
		}
	}()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	services, err := device.DiscoverServices([]bluetooth.UUID{uuid(protocol.ServiceUUID)})
	if err != nil {
		return nil, fmt.Errorf("ble: find the service: %w", err)
	}
	chars, err := services[0].DiscoverCharacteristics([]bluetooth.UUID{uuid(protocol.WriteCharUUID), uuid(protocol.NotifyCharUUID)})
	if err != nil {
		return nil, fmt.Errorf("ble: find the characteristics: %w", err)
	}
	c.write, c.notify = chars[0], chars[1]

	stream := link.NewStream(link.Buffer)
	c.stream = stream
	var warned atomic.Bool
	// Set before subscribing, because a failed subscription needs undoing too.
	c.subscribed = true
	err = c.notify.EnableNotifications(func(b []byte) {
		if stream.Push(b) {
			t.dropped.Add(1)
			if !warned.Swap(true) {
				log.Print("ble: the reader is behind; notification packets are being lost")
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("ble: subscribe: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c, nil
}

// watch ends the connection once the device reports that it has gone.
func (t *Transport) watch(c *conn) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-tick.C:
		}
		if up, err := c.device.Connected(); err != nil || !up {
			t.mu.Lock()
			if t.conn == c {
				t.conn = nil
			}
			t.mu.Unlock()
			c.close()
			return
		}
	}
}

// maxWrite is the longest write the connection takes in one piece, or 0 if the
// system does not say.
func maxWrite(c bluetooth.DeviceCharacteristic) int {
	n, err := c.GetMTU()
	if err != nil {
		return 0
	}
	// BlueZ gives the ATT MTU; CoreBluetooth gives the longest write itself.
	if runtime.GOOS == "linux" {
		return max(int(n)-attHeader, 0)
	}
	return int(n)
}

// Write implements link.Transport. The library does not split a long write, and
// part of a frame is no use to the machine, so one that does not fit is refused.
func (t *Transport) Write(ctx context.Context, b []byte) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c := t.current()
	if c == nil {
		return link.ErrNotConnected
	}
	if n := maxWrite(c.write); n > 0 && len(b) > n {
		return fmt.Errorf("ble: frame of %d bytes is longer than the %d this connection takes", len(b), n)
	}
	if _, err := c.write.WriteWithoutResponse(b); err != nil {
		return fmt.Errorf("ble: write: %w", err)
	}
	return nil
}

// Notifications implements link.Transport.
func (t *Transport) Notifications() <-chan []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stream == nil {
		return link.Closed()
	}
	return t.stream.C()
}

// Disconnect implements link.Transport. To give up on a Connect still running,
// end its context.
func (t *Transport) Disconnect() error {
	t.mu.Lock()
	c := t.conn
	t.conn = nil
	t.mu.Unlock()
	if c == nil {
		return nil
	}
	err := c.close()
	// CoreBluetooth only asks for the disconnection; give it time to happen
	// before a command line tool exits.
	for range 20 {
		if up, e := c.device.Connected(); e != nil || !up {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("ble: disconnect: %w", err)
	}
	return nil
}

// Dropped counts the notification packets lost because nobody was reading.
func (t *Transport) Dropped() uint64 { return t.dropped.Load() }

// WriteLimit is the longest write the connection takes, or 0 if unknown.
func (t *Transport) WriteLimit() int {
	if c := t.current(); c != nil {
		return maxWrite(c.write)
	}
	return 0
}

// PrivateAddress is the machine's address, so that output can hide it. It is
// not for printing.
func (t *Transport) PrivateAddress() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.known == nil {
		return ""
	}
	return t.known.String()
}
