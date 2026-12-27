package link

import (
	"bytes"
	"sync"
)

// Buffer is the number of notification packets a Stream holds for a reader
// that has fallen behind: about 25 s of weight readings.
const Buffer = 256

// Stream carries one connection's notifications from a Bluetooth callback to a
// reader. Push never blocks and may race with Close.
type Stream struct {
	mu     sync.Mutex
	ch     chan []byte
	closed bool
}

// NewStream returns an open stream holding up to size packets.
func NewStream(size int) *Stream {
	return &Stream{ch: make(chan []byte, size)}
}

// C is closed by Close, after the packets already pushed.
func (s *Stream) C() <-chan []byte { return s.ch }

// Push queues a copy of b. It reports true if the packet was lost because the
// buffer was full; a push after Close is ignored.
func (s *Stream) Push(b []byte) (dropped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	select {
	case s.ch <- bytes.Clone(b):
		return false
	default:
		return true
	}
}

// Close closes C. It may be called more than once.
func (s *Stream) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

var closedChan = func() chan []byte {
	c := make(chan []byte)
	close(c)
	return c
}()

// Closed is a channel that is already closed: what Notifications returns when
// there has been no connection.
func Closed() <-chan []byte { return closedChan }
