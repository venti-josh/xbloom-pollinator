package probe

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const tried = 11502 // 0x2CEE

func triedFrame(typ byte, payload ...byte) string {
	return hex.EncodeToString(protocol.Encode(protocol.Frame{Type: typ, Cmd: tried, Payload: payload}))
}

// dialMachine reports idle and its information at the handshake, and sends
// reply when it gets the tried code.
func dialMachine(reply ...[]byte) *fake {
	return &fake{reply: func(f *fake, frame protocol.Frame) {
		switch frame.Cmd {
		case 0x1F56:
			f.send(state(0x01), info(), water(1000))
		case tried:
			f.send(reply...)
		case 0x9E47:
			f.send(state(0x01))
		}
	}}
}

func tryRead(t *testing.T, f *fake, extra ...string) (int, string) {
	t.Helper()
	args := append([]string{"try-read", "--code", "11502", "--machine-empty", "--for", "30ms"}, extra...)
	return run(t, f, args...)
}

func TestTryReadRefusesBeforeConnecting(t *testing.T) {
	ok := []string{"--code", "11502", "--machine-empty"}
	with := func(extra ...string) []string { return append(slices.Clone(ok), extra...) }
	code := func(c string) []string { return []string{"--code", c, "--machine-empty"} }
	for name, args := range map[string][]string{
		"no --machine-empty":     {"--code", "11502"},
		"--machine-empty=false":  {"--code", "11502", "--machine-empty=false"},
		"no code":                {"--machine-empty"},
		"below the range":        code("11499"),
		"above the range":        code("11521"),
		"preset write":           code("11510"),
		"mode switch":            code("11511"),
		"preset write in hex":    code("0x2CF6"),
		"commit":                 code("8002"),
		"start":                  code("40518"),
		"start plus 65536":       code("77038"),
		"negative":               code("-1"),
		"a range":                code("11500-11520"),
		"a list":                 code("11500,11501"),
		"two codes":              with("--code", "11503"),
		"same code twice":        with("--code", "11502"),
		"a second argument":      with("11503"),
		"type 0":                 with("--type", "0"),
		"type 7":                 with("--type", "7"),
		"payload not hex":        with("--payload", "zz"),
		"payload half a byte":    with("--payload", "012"),
		"payload of 17 bytes":    with("--payload", strings.Repeat("01", 17)),
		"a frame in the payload": with("--payload", "580101421f0c000000017fcf"),
		"no time to listen":      with("--for", "0s"),
	} {
		t.Run(name, func(t *testing.T) {
			f := dialMachine()
			got, out := run(t, f, append([]string{"try-read"}, args...)...)
			if got != 2 || f.connects != 0 || len(f.written()) != 0 {
				t.Errorf("exit %d, %d connects, wrote %v:\n%s", got, f.connects, f.written(), out)
			}
		})
	}
	_, out := run(t, dialMachine(), "try-read", "--code", "11502")
	if !strings.Contains(out, "water") || !strings.Contains(out, "beans") {
		t.Errorf("does not say why --machine-empty is needed:\n%s", out)
	}
}

func TestTryReadAllowListHoldsAtTheSend(t *testing.T) {
	f := &fake{}
	if err := f.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := newSession(f, &strings.Builder{}, testPace)
	frame := func(typ byte, cmd uint16) []byte {
		return protocol.Encode(protocol.Frame{Type: typ, Cmd: cmd, Payload: []byte{1}})
	}
	// Even if the flags were not checked, the send is.
	for _, c := range []struct {
		typ byte
		cmd uint16
	}{{1, 0x1F42}, {2, 0x1F42}, {1, 0x9E46}, {2, 0x9E46}, {2, 11510}, {2, 11511}, {2, 8017}} {
		s.try = &attempted{typ: c.typ, cmd: c.cmd}
		if err := s.send(context.Background(), frame(c.typ, c.cmd)); err == nil {
			t.Errorf("type %d code 0x%04X was sent", c.typ, c.cmd)
		}
	}
	s.try = &attempted{typ: 2, cmd: tried}
	for name, b := range map[string][]byte{
		"another code":            frame(2, tried+1),
		"another type":            frame(1, tried),
		"cancel as a dial frame":  frame(2, 0x9E47),
		"a preset write instead":  frame(2, 11510),
		"joined to another frame": slices.Concat(frame(2, tried), frame(1, 0x9E46)),
	} {
		if err := s.send(context.Background(), b); err == nil {
			t.Errorf("%s was sent", name)
		}
	}
	if len(f.written()) != 0 {
		t.Fatalf("wrote %v", f.written())
	}
	if err := s.send(context.Background(), frame(2, tried)); err != nil {
		t.Fatal(err)
	}
	if err := s.send(context.Background(), frame(2, tried)); err == nil {
		t.Error("the code was sent twice")
	}
}

func TestTryReadSendsTheCodeOnce(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"defaults":         {nil, triedFrame(2, 1)},
		"type and payload": {[]string{"--type", "1", "--payload", "0102ff"}, triedFrame(1, 1, 2, 0xFF)},
		"no payload":       {[]string{"--payload", ""}, triedFrame(2)},
	} {
		t.Run(name, func(t *testing.T) {
			f := dialMachine()
			code, out := tryRead(t, f, c.args...)
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if want := []string{sessionStartHex, statusHex, c.want}; !slices.Equal(f.written(), want) {
				t.Errorf("wrote %v, want %v", f.written(), want)
			}
			if !strings.Contains(out, "state before sending: state 0x01: idle") {
				t.Errorf("state not printed:\n%s", out)
			}
			if f.closes == 0 {
				t.Error("left the link open")
			}
		})
	}
}

func TestTryReadSendsOnlyWhenIdle(t *testing.T) {
	for name, c := range map[string]struct {
		states []byte
		sends  bool
	}{
		"idle":           {[]byte{0x01}, true},
		"auto selector":  {[]byte{0x41}, true},
		"no state":       {nil, false},
		"armed":          {[]byte{0x1F}, false},
		"idle then busy": {[]byte{0x01, 0x10}, false},
		"no beans":       {[]byte{0x0F}, false},
		"saving presets": {[]byte{0x43}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{reply: func(f *fake, frame protocol.Frame) {
				if frame.Cmd == 0x1F56 {
					f.send(info())
					for _, s := range c.states {
						f.send(state(s))
					}
				}
			}}
			code, out := tryRead(t, f)
			sent := slices.Contains(f.written(), triedFrame(2, 1))
			if sent != c.sends || (code == 0) != c.sends {
				t.Errorf("exit %d, sent %v:\n%s", code, sent, out)
			}
			if !c.sends && !strings.Contains(out, "not sent") {
				t.Errorf("does not say it was not sent:\n%s", out)
			}
		})
	}
}

func TestTryReadCancelsAtOnceIfTheMachineStirs(t *testing.T) {
	for _, s := range []byte{0x1D, 0x1F, 0x1E, 0x22, 0x10, 0x23, 0x3B} {
		f := dialMachine(state(s))
		code, out := tryRead(t, f, "--for", "10s") // cancel does not wait for this
		want := []string{sessionStartHex, statusHex, triedFrame(2, 1), cancelHex}
		if code == 0 || !slices.Equal(f.written(), want) {
			t.Errorf("state %#x: exit %d, wrote %v:\n%s", s, code, f.written(), out)
		}
		for _, text := range []string{"SENT CANCEL", stateText(s), "check the machine", "state changed: yes"} {
			if !strings.Contains(out, text) {
				t.Errorf("state %#x: output lacks %q:\n%s", s, text, out)
			}
		}
	}
}

func TestTryReadSummary(t *testing.T) {
	f := dialMachine(notify(tried), notify(0x2CF8, 1, 2, 3, 4), notify(0x2CF8, 1, 2), water(2000), state(0x25), state(0x01))
	code, out := tryRead(t, f)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"rx " + hex.EncodeToString(notify(0x2CF8, 1, 2, 3, 4)), // printed in full
		"acknowledged: yes",
		"not in the baseline: 0x2CEE (data length 0), 0x2CF8 (data length 4, 2)\n",
		"state changed: yes: 0x01, then 0x25, 0x01",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "water weight 2.0 g") || strings.Contains(strings.ToLower(out), "preset data") {
		t.Errorf("unwanted output:\n%s", out)
	}
}

func TestTryReadSummaryOfSilence(t *testing.T) {
	code, out := tryRead(t, dialMachine())
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"acknowledged: no", "not in the baseline: none", "state changed: no"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestTryReadMasksTheSerialInReplies(t *testing.T) {
	long := notify(0x2CF8, []byte("...."+testSerial+"....")...)
	f := dialMachine(
		long,
		notify(0x2CF9, []byte(testSerial[3:11])...), // part of it
		long[:len(long)-6],                          // cut off before its end
	)
	_, out := tryRead(t, f)
	assertNoSerial(t, out)
	if !strings.Contains(out, "580207f82c") || !strings.Contains(out, "2e2e2e2e") {
		t.Errorf("the rest of the reply should show:\n%s", out)
	}
}

// Without the information frame the serial is unknown, so reply data could
// hold it unnoticed.
func TestTryReadHidesReplyDataWhenTheSerialIsUnknown(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		switch frame.Cmd {
		case 0x1F56:
			f.send(state(0x01))
		case tried:
			long := notify(0x2CF8, []byte(testSerial)...)
			f.send(long, long[:20])
		}
	}}
	code, out := tryRead(t, f)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	assertNoSerial(t, out)
	for _, want := range []string{"hidden", "0x2CF8 (data length 13)", "--show-private"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// runUntil is run with a context the test can cancel, as Ctrl-C does, and
// with the output visible while the command runs.
func runUntil(ctx context.Context, t link.Transport, out interface{ Write([]byte) (int, error) }, args ...string) int {
	p := testPace
	return Run(ctx, args, out, out, Deps{NewTransport: func() link.Transport { return t }, pace: &p})
}

var tryArgs = []string{"try-read", "--code", "11502", "--machine-empty", "--for", "30ms"}

func cancels(f *fake) (n int) {
	for _, w := range f.written() {
		if w == cancelHex {
			n++
		}
	}
	return n
}

func TestTryReadCancelsOnAnyStateNotKnownToBeHarmless(t *testing.T) {
	for name, packet := range map[string][]byte{
		"no water":            state(0x0C),
		"no beans":            state(0x0F),
		"coffee ready":        state(0x24),
		"unknown state":       state(0x99),
		"state zero":          state(0x00),
		"unreadable state":    notify(0x1F57),
		"joined after a good": slices.Concat(state(0x01), state(0x0F)),
	} {
		t.Run(name, func(t *testing.T) {
			f := dialMachine(packet)
			code, out := tryRead(t, f)
			if code == 0 || cancels(f) != 1 {
				t.Errorf("exit %d, %d cancels:\n%s", code, cancels(f), out)
			}
		})
	}
	for _, s := range []byte{0x01, 0x41, 0x25, 0x43} {
		f := dialMachine(state(s))
		if code, out := tryRead(t, f); code != 0 || cancels(f) != 0 {
			t.Errorf("state %#x: exit %d, %d cancels:\n%s", s, code, cancels(f), out)
		}
	}
}

func TestTryReadWriteErrorMayStillHaveSent(t *testing.T) {
	for name, c := range map[string]struct {
		reply   [][]byte
		cancels int
	}{
		"and the machine stirs":     {[][]byte{state(0x22)}, 1},
		"and the machine is silent": {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := dialMachine(c.reply...)
			f.writeErr = func(frame protocol.Frame) error {
				if frame.Cmd == tried {
					return errors.New("stack said no")
				}
				return nil
			}
			code, out := tryRead(t, f)
			if code != 1 || cancels(f) != c.cancels {
				t.Errorf("exit %d, %d cancels:\n%s", code, cancels(f), out)
			}
			if !strings.Contains(out, "may have been sent; check the machine") || strings.Contains(out, "not sent") {
				t.Errorf("wording:\n%s", out)
			}
		})
	}
}

func TestTryReadCancelThatFails(t *testing.T) {
	f := dialMachine(state(0x22))
	f.writeErr = func(frame protocol.Frame) error {
		if frame.Cmd == 0x9E47 {
			return errors.New("stack said no")
		}
		return nil
	}
	code, out := tryRead(t, f)
	if code != 1 || !strings.Contains(out, "CANCEL COULD NOT BE SENT") || !strings.Contains(out, "may still be armed") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestTryReadJudgesTheCancel(t *testing.T) {
	for name, c := range map[string]struct {
		reply, afterCancel [][]byte
		armed              bool
	}{
		"idle after":    {[][]byte{state(0x1F)}, [][]byte{state(0x01)}, false},
		"silence after": {[][]byte{state(0x1F)}, nil, true},
		"still armed":   {[][]byte{state(0x1F)}, [][]byte{state(0x01), state(0x1F)}, true},
		// An idle already waiting when cancel is sent says nothing about it.
		"idle queued before": {[][]byte{state(0x1F), state(0x01)}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := dialMachine()
			dial := f.reply
			f.reply = func(f *fake, frame protocol.Frame) {
				switch frame.Cmd {
				case tried:
					f.send(c.reply...)
				case 0x9E47:
					f.send(c.afterCancel...)
				default:
					dial(f, frame)
				}
			}
			code, out := tryRead(t, f)
			if code != 1 || cancels(f) != 1 || strings.Contains(out, "may still be armed") != c.armed {
				t.Errorf("exit %d, %d cancels, want armed warning %v:\n%s", code, cancels(f), c.armed, out)
			}
		})
	}
}

// writeLog records how many frames had been written when a text first appeared.
type writeLog struct {
	buf  bytes.Buffer // not embedded: its WriteString would bypass Write
	f    *fake
	text string
	at   []string
}

func (w *writeLog) Write(b []byte) (int, error) {
	if w.at == nil && strings.Contains(string(b), w.text) {
		w.at = w.f.written()
	}
	return w.buf.Write(b)
}

func TestTryReadSendsCancelBeforeSayingSo(t *testing.T) {
	f := dialMachine(state(0x22))
	out := &writeLog{f: f, text: "!!!"}
	runUntil(context.Background(), f, out, tryArgs...)
	if !slices.Contains(out.at, cancelHex) {
		t.Errorf("at the first warning, written: %v\n%s", out.at, out.buf.String())
	}
}

func TestTryReadCtrlC(t *testing.T) {
	for name, delay := range map[string]time.Duration{"state already waiting": 0, "state just after": 20 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			f := dialMachine()
			dial := f.reply
			f.reply = func(f *fake, frame protocol.Frame) {
				if frame.Cmd != tried {
					dial(f, frame)
					return
				}
				if delay == 0 {
					f.send(state(0x22))
				} else {
					time.AfterFunc(delay, func() { f.send(state(0x22)) })
				}
				stop()
			}
			var out bytes.Buffer
			code := runUntil(ctx, f, &out, "try-read", "--code", "11502", "--machine-empty", "--for", "10s")
			if code != 1 || cancels(f) != 1 {
				t.Errorf("exit %d, %d cancels:\n%s", code, cancels(f), out.String())
			}
		})
	}
}

// The listening time can run out with a state still waiting to be read. Which
// of the two is noticed first is chance, so this is tried many times.
func TestTryReadStateWaitingWhenTimeRunsOut(t *testing.T) {
	for range 40 {
		f := dialMachine(state(0x22))
		code, out := run(t, f, "try-read", "--code", "11502", "--machine-empty", "--for", "1ns")
		if code != 1 || cancels(f) != 1 {
			t.Fatalf("exit %d, %d cancels:\n%s", code, cancels(f), out)
		}
	}
}

func TestTryReadLinkLostAfterSending(t *testing.T) {
	f := dialMachine()
	dial := f.reply
	f.reply = func(f *fake, frame protocol.Frame) {
		if frame.Cmd == tried {
			f.drop()
			return
		}
		dial(f, frame)
	}
	code, out := tryRead(t, f)
	if code != 1 || !strings.Contains(out, "link was lost") || !strings.Contains(out, "check the machine") || !strings.Contains(out, "summary:") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// addressed is a transport that knows the machine's address, as on Linux.
type addressed struct{ *fake }

func (addressed) PrivateAddress() string { return "AA:BB:CC:11:22:33" }

func TestTryReadWarnsWhenTheAddressIsUnknown(t *testing.T) {
	const warning = "check replies for it before publishing"
	reply := notify(0x2CF8, 1, 2)
	_, out := tryRead(t, dialMachine(reply))
	w, r := strings.Index(out, warning), strings.Index(out, "rx "+hex.EncodeToString(reply))
	if w < 0 || r < 0 || w > r {
		t.Errorf("no warning before the reply:\n%s", out)
	}
	var known bytes.Buffer
	if code := runUntil(context.Background(), addressed{dialMachine(reply)}, &known, tryArgs...); code != 0 || strings.Contains(known.String(), warning) {
		t.Errorf("exit %d:\n%s", code, known.String())
	}
}
