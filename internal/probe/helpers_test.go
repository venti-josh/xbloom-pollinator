package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// A made-up serial: 13 bytes, as in docs/protocol.md.
const testSerial = "TESTSERIAL001"

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func notify(cmd uint16, data ...byte) []byte {
	return protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: cmd, Payload: append([]byte{0xC1}, data...)})
}

func state(s byte) []byte { return notify(0x1F57, s, 0, 0, 0) }

func water(milligrams float32) []byte {
	return notify(0x9E4B, binary.LittleEndian.AppendUint32(nil, math.Float32bits(milligrams))...)
}

func infoData() []byte {
	d := make([]byte, 37)
	copy(d, testSerial)
	copy(d[13:], "J15")
	copy(d[19:], "V12.0D.500")
	d[33], d[34], d[36] = 1, 2, 3
	return d
}

func info() []byte { return notify(0x9E49, infoData()...) }

// fake is a Transport scripted by the test.
type fake struct {
	mu       sync.Mutex
	stream   *link.Stream
	writes   [][]byte
	connects int
	closes   int
	// reply returns the packets the machine sends after a write.
	reply func(f *fake, frame protocol.Frame)
	// writeErr, if set, is what a write returns. The frame still reaches the
	// machine, as a write that reports failure may.
	writeErr func(frame protocol.Frame) error
	// connectErr, if set, decides whether the nth connect (from 1) fails.
	connectErr func(n int) error
}

func (f *fake) Connect(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connects++
	if f.connectErr != nil {
		if err := f.connectErr(f.connects); err != nil {
			return err
		}
	}
	f.stream = link.NewStream(link.Buffer)
	return nil
}

func (f *fake) Write(ctx context.Context, b []byte) error {
	frame, err := protocol.Decode(b)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.writes = append(f.writes, bytes.Clone(b))
	f.mu.Unlock()
	if f.reply != nil {
		f.reply(f, frame)
	}
	if f.writeErr != nil {
		return f.writeErr(frame)
	}
	return nil
}

func (f *fake) send(packets ...[]byte) {
	f.mu.Lock()
	s := f.stream
	f.mu.Unlock()
	for _, p := range packets {
		s.Push(p)
	}
}

func (f *fake) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stream.Close()
}

func (f *fake) Notifications() <-chan []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stream == nil {
		return link.Closed()
	}
	return f.stream.C()
}

func (f *fake) Disconnect() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
	if f.stream != nil {
		f.stream.Close()
	}
	return nil
}

func (f *fake) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s []string
	for _, w := range f.writes {
		s = append(s, hex.EncodeToString(w))
	}
	return s
}

var testPace = pace{
	beforeWake:   10 * time.Millisecond,
	sessionStart: time.Millisecond,
	handshake:    5 * time.Millisecond,
	dose:         time.Millisecond,
	cup:          time.Millisecond,
	arm:          100 * time.Millisecond,
	baseline:     10 * time.Millisecond,
	afterCancel:  20 * time.Millisecond,
	afterStop:    100 * time.Millisecond,
	weights:      time.Hour,
	connect:      time.Second,
	retry:        time.Millisecond,
	retryMax:     2 * time.Millisecond,
}

// run executes a subcommand against f and returns the exit code and all output.
func run(t *testing.T, f *fake, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	p := testPace
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := Run(ctx, args, &out, &out, Deps{NewTransport: func() link.Transport { return f }, pace: &p})
	return code, out.String()
}
