package link

import (
	"sync"
	"testing"
)

func TestStreamDeliversACopy(t *testing.T) {
	s := NewStream(1)
	b := []byte{1, 2, 3}
	if s.Push(b) {
		t.Fatal("reported a drop with room in the buffer")
	}
	b[0] = 9 // Bluetooth libraries may reuse the buffer.
	if got := <-s.C(); got[0] != 1 {
		t.Fatalf("got %v, want the bytes as pushed", got)
	}
}

func TestStreamFullReportsDropWithoutBlocking(t *testing.T) {
	s := NewStream(1)
	s.Push([]byte{1})
	if !s.Push([]byte{2}) {
		t.Fatal("a full buffer must report the drop")
	}
	if got := <-s.C(); got[0] != 1 {
		t.Fatalf("got %v, want the first packet", got)
	}
}

func TestStreamClose(t *testing.T) {
	s := NewStream(4)
	s.Push([]byte{1})
	s.Close()
	s.Close()
	if s.Push([]byte{2}) {
		t.Error("a push after close is not a buffer drop")
	}
	var n int
	for range s.C() {
		n++
	}
	if n != 1 {
		t.Errorf("read %d packets before the channel closed, want 1", n)
	}
}

// Run with -race: callbacks may still be arriving while the link closes.
func TestStreamCloseRacesPush(t *testing.T) {
	for range 200 {
		s := NewStream(2)
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					s.Push([]byte{1})
				}
			}()
		}
		s.Close()
		wg.Wait()
	}
}

func TestClosed(t *testing.T) {
	if _, ok := <-Closed(); ok {
		t.Fatal("Closed returned an open channel")
	}
}
