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
	// How long macOS has to answer a connection before the adapter is reset.
	connectStuck = 15 * time.Second
	// The longest Disconnect waits, past a stuck connection's reset.
	disconnectBound = 30 * time.Second
	// For an attempt to report where it got to once its context has ended.
	reportGrace = time.Second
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

// reset drops the CoreBluetooth managers; the next enable makes new ones.
func reset() {
	enableMu.Lock()
	defer enableMu.Unlock()
	log.Print("ble: the system never answered a connection; resetting Bluetooth")
	if err := adapter.Reset(); err != nil {
		log.Printf("ble: reset: %v", err)
	}
	enabled = false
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

// conn is one connection. It implements link.Session.
type conn struct {
	device        bluetooth.Device
	write, notify bluetooth.DeviceCharacteristic
	stream        *link.Stream
	subscribed    bool
	stop          chan struct{}
	once          sync.Once
}

func (c *conn) Stream() *link.Stream { return c.stream }

func (c *conn) Alive() bool {
	up, err := c.device.Connected()
	return err == nil && up
}

// Watch asks the device whether it is still there.
func (c *conn) Watch(lost func()) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-tick.C:
		}
		if !c.Alive() {
			lost()
			return
		}
	}
}

// Close turns off the subscription, disconnects and waits for the system to
// say the device has gone. If it has not, it returns an error and may be called
// again; the Lifecycle never calls it twice at once.
func (c *conn) Close() error {
	c.once.Do(func() {
		close(c.stop)
		// BlueZ keeps a watcher per subscription until it is turned off.
		// CoreBluetooth drops it with the connection, and would wait 10 s for
		// an answer from a machine that has gone.
		if c.subscribed && runtime.GOOS != "darwin" {
			c.notify.EnableNotifications(nil)
		}
	})
	err := c.device.Disconnect()
	// CoreBluetooth only asks for the disconnection.
	for range 20 {
		if !c.Alive() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	switch {
	case !c.Alive():
		return nil
	case err != nil:
		return fmt.Errorf("ble: disconnect: %w", err)
	default:
		return errors.New("ble: the device is still connected after disconnecting")
	}
}

// Transport is the machine over Bluetooth. It implements link.Transport.
type Transport struct {
	life    *link.Lifecycle
	writeMu sync.Mutex
	dropped atomic.Uint64

	mu     sync.Mutex
	known  *bluetooth.Address
	direct bool // whether to try the known address before scanning
}

var (
	_ link.Transport = (*Transport)(nil)
	_ link.Session   = (*conn)(nil)
)

// NewBLE returns a *Transport, which also has Dropped, WriteLimit and
// PrivateAddress. It does nothing until Connect.
func NewBLE() link.Transport {
	return &Transport{life: link.NewLifecycle(disconnectBound, reportGrace)}
}

func (t *Transport) current() *conn {
	c, _ := t.life.Current().(*conn)
	return c
}

// Connect implements link.Transport. The library's calls cannot be cancelled,
// so when ctx ends the attempt is left to finish and then undone; the next
// Connect and Disconnect wait for that.
func (t *Transport) Connect(ctx context.Context) error {
	return t.life.Connect(ctx, func(ctx context.Context) (link.Session, error) {
		c, err := t.attempt(ctx)
		if c == nil {
			return nil, err // not a nil *conn, which would not be a nil Session
		}
		return c, err
	})
}

// attempt connects to the address used last and, if that fails, scans for the
// machine in the same attempt. If ctx ran out on the address, the next attempt
// scans straight away; after a scan that found nothing, the next one tries the
// address again. A connection returned with an error still has to be closed.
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
			return c, err
		}
		if c != nil && c.Close() != nil {
			return c, err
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
		return nil, fmt.Errorf("ble: %w: %w", link.ErrNotFound, err)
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

// dial connects and subscribes. If it fails after connecting it returns the
// connection too, for the caller to close.
func (t *Transport) dial(ctx context.Context, address bluetooth.Address) (*conn, error) {
	// The library gives up after 10 s on macOS by cancelling, and then waits
	// for CoreBluetooth to answer the cancel, which it may never do. Reset
	// ends that wait.
	var unstick func()
	if runtime.GOOS == "darwin" {
		unstick = reset
	}
	device, err := link.Unstick(func() (bluetooth.Device, error) {
		return adapter.Connect(address, bluetooth.ConnectionParams{})
	}, connectStuck, unstick)
	if err != nil {
		return nil, fmt.Errorf("ble: connect: %w", err)
	}
	// On macOS a refused connection can come back as no device and no error.
	if device == (bluetooth.Device{}) {
		return nil, errors.New("ble: connect: refused")
	}
	stream := link.NewStream(link.Buffer)
	c := &conn{device: device, stream: stream, stop: make(chan struct{})}

	if err := ctx.Err(); err != nil {
		return c, err
	}
	services, err := device.DiscoverServices([]bluetooth.UUID{uuid(protocol.ServiceUUID)})
	if err != nil {
		return c, fmt.Errorf("ble: find the service: %w", err)
	}
	chars, err := services[0].DiscoverCharacteristics([]bluetooth.UUID{uuid(protocol.WriteCharUUID), uuid(protocol.NotifyCharUUID)})
	if err != nil {
		return c, fmt.Errorf("ble: find the characteristics: %w", err)
	}
	c.write, c.notify = chars[0], chars[1]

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
		return c, fmt.Errorf("ble: subscribe: %w", err)
	}
	return c, ctx.Err()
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
func (t *Transport) Notifications() <-chan []byte { return t.life.Notifications() }

// Disconnect implements link.Transport. It also waits for an attempt that
// Connect gave up on, so that a program does not exit with one still dialling.
func (t *Transport) Disconnect() error { return t.life.Disconnect() }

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
