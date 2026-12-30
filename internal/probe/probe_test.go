package probe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venti-josh/xbloom-pollinator/internal/link"
	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

const (
	sessionStartHex = "580101a41f1400000001b900000001000000bdd1"
	statusHex       = "580101561f0c00000001c015"
	cancelHex       = "580101479e0c00000001553e"
)

var loadHex = []string{
	sessionStartHex,
	statusHex,
	"580101a61f180000000100000000000000000f00000050fd",
	"580101a81f14000000010000dc420000b44221a1",
	"580101411f2f0000000120325c0202d300781e465b0200fb00001e415a0200fb00001e375a0200fb00001e3ca091da",
}

// machine acknowledges every command and sends final after the recipe.
func machine(final byte) func(*fake, protocol.Frame) {
	return func(f *fake, frame protocol.Frame) {
		f.send(notify(frame.Cmd))
		switch frame.Cmd {
		case 0x1F56:
			f.send(info())
		case 0x1F41:
			f.send(state(0x1D), state(final))
		case 0x9E47:
			f.send(state(0x01))
		}
	}
}

func TestLoadExampleSendsTheDocumentedSequence(t *testing.T) {
	doc, err := os.ReadFile("../../docs/protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range loadHex {
		if !strings.Contains(string(doc), h) {
			t.Errorf("%s is not in docs/protocol.md", h)
		}
	}
	f := &fake{reply: machine(0x1F)}
	code, out := run(t, f, "load-example")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !slices.Equal(f.written(), loadHex) {
		t.Errorf("wrote %v\nwant  %v", f.written(), loadHex)
	}
	for _, want := range []string{"ARMED", "probe cancel", "acknowledgement of 0x1F41", "serial [redacted]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	assertNoSerial(t, out)
	if f.closes == 0 {
		t.Error("left the link open")
	}
}

func TestLoadExampleNotArmed(t *testing.T) {
	for name, c := range map[string]struct {
		reply func(*fake, protocol.Frame)
		want  string
	}{
		"silence":  {nil, "no armed state"},
		"no water": {machine(0x0C), "no water"},
		"no beans": {machine(0x0F), "no beans"},
		"auto":     {machine(0x41), "0x41"},
		"armed before the recipe": {func(f *fake, frame protocol.Frame) {
			if frame.Cmd == 0x1F56 {
				f.send(state(0x1F))
			}
		}, "no armed state"},
		"link lost": {func(f *fake, frame protocol.Frame) {
			if frame.Cmd == 0x1F41 {
				f.drop()
			}
		}, "link lost"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out := run(t, &fake{reply: c.reply}, "load-example")
			if code == 0 {
				t.Fatalf("exit 0:\n%s", out)
			}
			if !strings.Contains(out, "ARMED STATE NOT SEEN") || !strings.Contains(out, c.want) {
				t.Errorf("output lacks ARMED STATE NOT SEEN and %q:\n%s", c.want, out)
			}
		})
	}
}

func TestLoadExampleArmedStateJoinedWithALaterOne(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x1F41 {
			f.send(slices.Concat(state(0x1F), state(0x01)))
		}
	}}
	code, out := run(t, f, "load-example")
	if code != 0 || !strings.Contains(out, "ARMED: the machine reported state 0x1F") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestSendRefusesAnythingThatCouldBrew(t *testing.T) {
	f := &fake{}
	if err := f.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := newSession(f, &strings.Builder{}, testPace)
	frame := func(typ byte, cmd uint16) []byte {
		return protocol.Encode(protocol.Frame{Type: typ, Cmd: cmd, Payload: []byte{1}})
	}
	for name, b := range map[string][]byte{
		"commit":           frame(1, 0x1F42),
		"start":            frame(1, 0x9E46),
		"brew and quit":    frame(1, 8017),
		"manual pour":      frame(1, 4506),
		"preset write":     frame(2, 0x2CF6),
		"joined to cancel": slices.Concat(frame(1, 0x9E47), frame(1, 0x9E46)),
		"garbage":          {1, 2, 3},
	} {
		if err := s.send(context.Background(), b); err == nil {
			t.Errorf("%s was sent", name)
		}
	}
	if len(f.written()) != 0 {
		t.Errorf("wrote %v", f.written())
	}
}

func TestNoSubcommandBrews(t *testing.T) {
	for _, name := range []string{"commit", "start", "brew"} {
		f := &fake{}
		if code, _ := run(t, f, name); code != 2 || f.connects != 0 {
			t.Errorf("%s: exit %d, %d connects", name, code, f.connects)
		}
	}
}

func TestStatus(t *testing.T) {
	f := &fake{reply: machine(0x1F)}
	code, out := run(t, f, "status", "--for", "50ms")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if want := []string{sessionStartHex, statusHex}; !slices.Equal(f.written(), want) {
		t.Errorf("wrote %v, want %v", f.written(), want)
	}
	for _, want := range []string{"V12.0D.500", " rx 580207561f", "Z tx " + statusHex} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	assertNoSerial(t, out)
}

func TestStatusWithSilentMachineFails(t *testing.T) {
	if code, out := run(t, &fake{}, "status", "--for", "20ms"); code == 0 {
		t.Fatalf("exit 0:\n%s", out)
	}
}

func TestCancel(t *testing.T) {
	f := &fake{reply: machine(0x1F)}
	code, out := run(t, f, "cancel")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if want := []string{sessionStartHex, statusHex, cancelHex}; !slices.Equal(f.written(), want) {
		t.Errorf("wrote %v, want %v", f.written(), want)
	}
	if !strings.Contains(out, "state 0x01") {
		t.Errorf("does not report the state:\n%s", out)
	}
}

func TestCancelStillArmedFails(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x9E47 {
			f.send(state(0x1F))
		}
	}}
	if code, out := run(t, f, "cancel"); code == 0 {
		t.Fatalf("exit 0:\n%s", out)
	}
}

func TestHoldReconnectsAndSummarises(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd != 0x1F56 {
			return
		}
		f.send(water(1000), water(3000), water(2000), state(0x01))
		if f.connects == 1 {
			f.drop()
		}
	}}
	// The second connect fails once before the link comes back.
	f.connectErr = func(n int) error {
		if n == 2 {
			return errors.New("not found")
		}
		return nil
	}
	code, out := run(t, f, "hold", "--for", "300ms")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"link lost", "reconnected after", "drops: 1", "notifications: 8", "water weight: 3 readings", "1.0 to 3.0 g", "state 0x01", "not found"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "water weight 1.0 g") {
		t.Errorf("weights should be summarised:\n%s", out)
	}
	want := []string{sessionStartHex, statusHex, sessionStartHex, statusHex}
	if !slices.Equal(f.written(), want) {
		t.Errorf("wrote %v, want %v", f.written(), want)
	}
}

func TestHoldCanPrintEveryWeight(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x1F56 {
			f.send(water(1000))
		}
	}}
	_, out := run(t, f, "hold", "--for", "50ms", "--summarize-weights=false")
	if !strings.Contains(out, "water weight 1.0 g") {
		t.Errorf("weight not printed:\n%s", out)
	}
}

func TestHoldPrintsWeightSummaryPeriodically(t *testing.T) {
	f := &fake{}
	f.reply = func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x1F56 {
			f.send(water(1000))
		}
	}
	var out strings.Builder
	p := testPace
	p.weights = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel) // as Ctrl-C would
	code := Run(ctx, []string{"hold"}, &out, &out, Deps{NewTransport: func() link.Transport { return f }, pace: &p})
	s := out.String()
	if code != 0 || strings.Index(s, "water weight: 1 readings") < 0 || strings.Index(s, "water weight: 1 readings") > strings.Index(s, "summary") {
		t.Errorf("exit %d:\n%s", code, s)
	}
}

func TestHoldNeverConnected(t *testing.T) {
	f := &fake{connectErr: func(int) error { return errors.New("no machine") }}
	code, out := run(t, f, "hold", "--for", "30ms")
	if code == 0 || !strings.Contains(out, "never connected") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestHoldEndingDisconnectedFails(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x1F56 {
			f.drop()
		}
	}}
	f.connectErr = func(n int) error {
		if n > 1 {
			return errors.New("gone")
		}
		return nil
	}
	code, out := run(t, f, "hold", "--for", "50ms")
	if code == 0 || !strings.Contains(out, "drops: 1") || !strings.Contains(out, "not reconnected") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestScanPrintsOnlyTheNamePrefix(t *testing.T) {
	var out strings.Builder
	scan := func(ctx context.Context, found func(link.Advert)) error {
		found(link.Advert{Name: "XBLOOM " + testSerial, RSSI: -60, HasService: true})
		<-ctx.Done()
		return nil
	}
	code := Run(context.Background(), []string{"scan", "--for", "10ms"}, &out, &out, Deps{Scan: scan})
	if code != 0 || !strings.Contains(out.String(), `name "XBLOOM`) || !strings.Contains(out.String(), "-60") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
	assertNoSerial(t, out.String())
}

func TestScanFindingNothingFails(t *testing.T) {
	var out strings.Builder
	scan := func(ctx context.Context, found func(link.Advert)) error { <-ctx.Done(); return nil }
	if code := Run(context.Background(), []string{"scan", "--for", "5ms"}, &out, &out, Deps{Scan: scan}); code != 1 {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestMCPCheck(t *testing.T) {
	code, out := run(t, &fake{}, "mcp-check")
	if code != 0 || !strings.Contains(out, "ping") || !strings.Contains(out, "127.0.0.1:") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"hold", "--help"}} {
		code, out := run(t, &fake{}, args...)
		if code != 0 || !strings.Contains(out, "hold") {
			t.Errorf("%v: exit %d:\n%s", args, code, out)
		}
	}
	if code, _ := run(t, &fake{}); code != 2 {
		t.Errorf("no arguments: exit %d, want 2", code)
	}
}

// A state seen before the cancel says nothing about what the cancel did.
func TestCancelFollowedBySilenceFails(t *testing.T) {
	for name, afterCancel := range map[string][][]byte{
		"silence":       nil,
		"only an ack":   {notify(0x9E47)},
		"only weights":  {water(1)},
		"unknown state": {state(0x77)},
		"still armed":   {state(0x01), state(0x1F)},
		"no beans":      {state(0x0F)},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{reply: func(f *fake, frame protocol.Frame) {
				switch frame.Cmd {
				case 0x1F56:
					f.send(state(0x01), info())
				case 0x9E47:
					f.send(afterCancel...)
				}
			}}
			code, out := run(t, f, "cancel")
			if code == 0 || !strings.Contains(out, "may still be armed") {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}

func TestStatusSaysWhatWasDecoded(t *testing.T) {
	for name, c := range map[string]struct {
		packets [][]byte
		code    int
		want    string
	}{
		"both":        {[][]byte{state(0x01), info()}, 0, "machine state decoded: yes; machine information decoded: yes"},
		"state only":  {[][]byte{state(0x01)}, 0, "machine state decoded: yes; machine information decoded: no"},
		"info only":   {[][]byte{info()}, 0, "machine state decoded: no; machine information decoded: yes"},
		"only weight": {[][]byte{water(1), notify(0x1F56)}, 1, "machine state decoded: no; machine information decoded: no"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{reply: func(f *fake, frame protocol.Frame) {
				if frame.Cmd == 0x1F56 {
					f.send(c.packets...)
				}
			}}
			code, out := run(t, f, "status", "--for", "30ms")
			if code != c.code || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, want %d and %q:\n%s", code, c.code, c.want, out)
			}
		})
	}
}

func TestEveryCommandDisconnectsWhenConnectFails(t *testing.T) {
	for _, name := range []string{"status", "hold", "load-example", "cancel"} {
		f := &fake{connectErr: func(int) error { return errors.New("no machine") }}
		args := []string{name}
		if name == "hold" {
			args = append(args, "--for", "20ms")
		}
		if code, out := run(t, f, args...); code == 0 || f.closes == 0 {
			t.Errorf("%s: exit %d, %d disconnects:\n%s", name, code, f.closes, out)
		}
	}
}

func TestHoldSaysWhenTheBluetoothStackIsStuck(t *testing.T) {
	f := &fake{connectErr: func(int) error { return fmt.Errorf("%w: %w", link.ErrBusy, context.DeadlineExceeded) }}
	_, out := run(t, f, "hold", "--for", "20ms")
	if !strings.Contains(out, "stop probe and start it again") {
		t.Errorf("output:\n%s", out)
	}
}

// The advertised name need not start with XBLOOM: the service is what counts.
func TestScanDoesNotFaultAMachineByItsName(t *testing.T) {
	var out strings.Builder
	scan := func(ctx context.Context, found func(link.Advert)) error {
		found(link.Advert{Name: "OTHER " + testSerial, RSSI: -61, HasService: true})
		<-ctx.Done()
		return nil
	}
	code := Run(context.Background(), []string{"scan", "--for", "10ms"}, &out, &out, Deps{Scan: scan})
	got := out.String()
	if code != 0 || strings.Contains(got, "XBLOOM") || !strings.Contains(got, "name not shown") || !strings.Contains(got, "service advertised: yes") {
		t.Errorf("exit %d:\n%s", code, got)
	}
	assertNoSerial(t, got)
}

func TestHoldWakesARestingAndASleepingMachine(t *testing.T) {
	asleep := protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: 0x1F49, Payload: []byte{0xC1}})
	handshakes := 0
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd != 0x1F56 {
			return
		}
		switch handshakes++; handshakes {
		case 1:
			f.send(state(0x41), state(0x0A))
		case 2: // the second rest is let be, the sleep is not
			f.send(state(0x41), state(0x0A), asleep)
		case 3: // used by hand after falling asleep: nothing may be sent
			f.send(state(0x41), asleep, state(0x22))
		}
	}}
	code, out := run(t, f, "hold", "--for", "300ms", "--wake")
	if code != 0 || handshakes != 3 {
		t.Errorf("exit %d after %d handshakes, want 0 after 3:\n%s", code, handshakes, out)
	}
	if !strings.Contains(out, "nothing sent") {
		t.Errorf("does not say that it left the machine alone:\n%s", out)
	}
}

func TestHoldLeavesTheMachineAsleep(t *testing.T) {
	f := &fake{reply: func(f *fake, frame protocol.Frame) {
		if frame.Cmd == 0x1F56 {
			f.send(state(0x0A), protocol.Encode(protocol.Frame{Type: protocol.TypeNotify, Cmd: 0x1F49, Payload: []byte{0xC1}}))
		}
	}}
	if _, out := run(t, f, "hold", "--for", "100ms"); len(f.written()) != 2 {
		t.Errorf("wrote %v:\n%s", f.written(), out)
	}
}
