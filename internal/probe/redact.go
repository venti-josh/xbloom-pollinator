package probe

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/venti-josh/xbloom-pollinator/internal/protocol"
)

// The machine information notification (docs/protocol.md, "Machine
// information"). Its data starts with the serial number.
const (
	cmdMachineInfo = 0x9E49
	// Any notification with this low byte is treated as machine information,
	// because the full code is inferred and not yet seen.
	infoLowByte = 0x49

	serialLen = 13
	// The documented data is 34 bytes at least, and its last field ends at 37.
	infoMin, infoMax = 34, 37
	// Firmware V12.0D.500 sends this many, with 0xFF where the model would be.
	infoMeasured = 63
)

var noModel = bytes.Repeat([]byte{0xFF}, 6)

// redactor turns received packets into printable text, leaving out the
// machine's serial number and Bluetooth address. Captures of this output are
// published. Where it cannot tell what bytes are, it hides them.
type redactor struct {
	off bool // show everything
	// hideUnknown hides the data of all but state and weight notifications,
	// for when replies may hold a serial number that has not been learned.
	hideUnknown bool
	// addressKnown is set once the machine's Bluetooth address is learned.
	addressKnown bool
	secrets      [][]byte // byte strings learned to be private
}

// rxFrame is one frame of a packet, ready to print.
type rxFrame struct {
	hex, desc string
	frame     protocol.Frame
	ok        bool // frame holds a frame whose checksum matched
	info      bool // the machine information was read
}

// packet splits b into frames and renders each.
func (r *redactor) packet(b []byte) []rxFrame {
	var out []rxFrame
	for _, part := range protocol.Split(b) {
		out = append(out, r.render(part))
	}
	return out
}

func (r *redactor) render(b []byte) rxFrame {
	f, err := protocol.Decode(b)
	rx := rxFrame{frame: f, ok: err == nil}
	switch {
	case len(b) > 3 && b[3] == infoLowByte && !(err == nil && plain(f)):
		r.machineInfo(&rx, b, err)
	case r.hideUnknown && !r.off && !(err == nil && plain(f)):
		rx.hex, rx.desc = hidden(b), "data hidden"
		if err == nil {
			rx.desc = describe(f) + ", data hidden"
		}
	case err == nil:
		rx.hex, rx.desc = r.hex(b, nil), describe(f)
	case r.off || harmless(b):
		rx.hex, rx.desc = r.hex(b, nil), "unreadable: "+err.Error()
	default:
		// It may be a piece of the machine information frame.
		rx.hex, rx.desc = hidden(b), "unreadable: "+err.Error()+", data hidden"
	}
	rx.desc = r.text(rx.desc)
	return rx
}

// plain reports whether a frame has no room for anything private.
func plain(f protocol.Frame) bool {
	_, state := stateOf(f)
	_, _, weight := weightOf(f)
	return state || weight || len(f.Payload) <= 1
}

// secretRun is how much of a secret is enough to hide, so that a piece of one
// does not show.
const secretRun = 6

// harmless reports whether an unreadable element is plainly the start of some
// other notification, with no machine information frame inside it.
func harmless(b []byte) bool {
	if len(b) < 9 || !bytes.HasPrefix(b, []byte{0x58, 0x02, 0x07}) {
		return false
	}
	for i := 1; i+3 < len(b); i++ {
		if b[i] == 0x58 && b[i+3] == infoLowByte {
			return false
		}
	}
	return true
}

// hidden keeps only the frame header of b, if it has one.
func hidden(b []byte) string {
	head := 0
	if len(b) >= 9 && b[0] == 0x58 && (b[1] == 0x01 || b[1] == 0x02) {
		head = 9
	}
	if len(bytes.Trim(b[head:], "\x00")) == 0 {
		return fmt.Sprintf("%x[%d zero bytes]", b[:head], len(b)-head)
	}
	return fmt.Sprintf("%x[%d bytes hidden]", b[:head], len(b)-head)
}

func (r *redactor) machineInfo(rx *rxFrame, b []byte, err error) {
	f := rx.frame
	if err == nil && f.Type == protocol.TypeNotify && f.Cmd == cmdMachineInfo &&
		len(f.Payload) > 0 && f.Payload[0] == 0xC1 {
		d := f.Payload[1:]
		documented := len(d) >= infoMin && len(d) <= infoMax
		measured := len(d) == infoMeasured && bytes.Equal(d[13:19], noModel)
		if documented || measured {
			serial, ok1 := textField(d[:serialLen])
			model, ok2 := textField(d[13:19])
			firmware, ok3 := textField(d[19:29])
			if ok1 && (ok2 || measured) && ok3 && len(serial) >= 4 && len(firmware) > 1 &&
				firmware[0] == 'V' && firmware[1] >= '0' && firmware[1] <= '9' {
				shown, mask := "[redacted]", make([]bool, len(b))
				if r.off {
					shown = fmt.Sprintf("%q", serial)
				} else {
					r.secrets = append(r.secrets, []byte(serial))
					for i := range serialLen {
						mask[10+i] = true
					}
					maskUnknown(mask[10:len(b)-2], d, measured)
					// The checksum is computed over the serial.
					mask[len(b)-2], mask[len(b)-1] = true, true
				}
				rx.hex, rx.info = r.hex(b, mask), true
				if measured {
					rest := "not decoded"
					if !r.off {
						rest = "not decoded and hidden except a known mode value"
					}
					rx.desc = fmt.Sprintf("machine information: serial %s, firmware %q, %d further bytes %s",
						shown, firmware, len(d)-29, rest)
					return
				}
				rx.desc = fmt.Sprintf("machine information: serial %s, model %q, firmware %q, water level %d, system status %d",
					shown, model, firmware, d[33], byteAt(d, 34))
				if len(d) > 36 {
					rx.desc += fmt.Sprintf(", water volume %d", d[36])
				}
				return
			}
		}
	}
	why := "unexpected layout"
	if err != nil {
		why = err.Error()
	}
	if r.off {
		rx.hex, rx.desc = r.hex(b, nil), "machine information: "+why
		return
	}
	rx.hex, rx.desc = hidden(b), fmt.Sprintf("machine information: %s, data hidden", why)
}

// maskUnknown marks the bytes of the information data d, from the end of the
// firmware version on, whose meaning is not known: they may identify the
// machine. The documented layout names the water level (33), system status (34)
// and water volume (36). In the measured one only the mode (51 to 54) is read,
// and only when it holds a value command 11511 takes.
func maskUnknown(mask []bool, d []byte, measured bool) {
	for i := 29; i < len(d); i++ {
		mask[i] = measured || (i != 33 && i != 34 && i != 36)
	}
	if !measured {
		return
	}
	switch string(d[51:55]) {
	case "\x91\x32\x78\x56", "\x00\x00\x00\x00": // Auto, Pro
		clear(mask[51:55])
	}
}

func byteAt(b []byte, i int) byte {
	if i < len(b) {
		return b[i]
	}
	return 0
}

// textField reads printable ASCII followed only by NUL padding.
func textField(b []byte) (string, bool) {
	s := strings.TrimRight(string(b), "\x00")
	for _, c := range []byte(s) {
		if c < 0x20 || c > 0x7E {
			return "", false
		}
	}
	return s, true
}

// hex renders b with "xx" for the masked bytes and for any run of a learned
// secret.
func (r *redactor) hex(b []byte, mask []bool) string {
	if mask == nil {
		mask = make([]bool, len(b))
	}
	if !r.off {
		for _, s := range r.secrets {
			n := min(len(s), secretRun)
			for i := 0; i+n <= len(b); i++ {
				if bytes.Contains(s, b[i:i+n]) {
					for j := range n {
						mask[i+j] = true
					}
				}
			}
		}
	}
	var sb strings.Builder
	for i, c := range b {
		if mask[i] {
			sb.WriteString("xx")
		} else {
			fmt.Fprintf(&sb, "%02x", c)
		}
	}
	return sb.String()
}

// address records the machine's Bluetooth address so that its bytes, in either
// order, are hidden in frames. Addresses in text are hidden by their shape.
func (r *redactor) address(s string) {
	mac, err := hex.DecodeString(strings.NewReplacer(":", "", "-", "", "_", "").Replace(s))
	if err != nil || len(mac) != 6 {
		return // macOS gives a UUID of its own, not the address
	}
	reversed := slices.Clone(mac)
	slices.Reverse(reversed)
	r.secrets = append(r.secrets, mac, reversed)
	r.addressKnown = true
}

var (
	uuidShape = regexp.MustCompile(`(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)
	macShape  = regexp.MustCompile(`(?i)([0-9a-f]{2}[:_-]){5}[0-9a-f]{2}`)
)

// text hides private values in a line of output, including error messages from
// the Bluetooth stack, which name devices by address.
func (r *redactor) text(s string) string {
	if r.off {
		return s
	}
	s = uuidShape.ReplaceAllStringFunc(s, func(u string) string {
		switch strings.ToLower(u) {
		case protocol.ServiceUUID, protocol.WriteCharUUID, protocol.NotifyCharUUID:
			return u
		}
		return "[address]"
	})
	s = macShape.ReplaceAllString(s, "[address]")
	for _, secret := range r.secrets {
		if _, ok := textField(secret); ok {
			s = strings.ReplaceAll(s, string(secret), "[redacted]")
		}
	}
	return s
}

// stateNames are the machine states of docs/protocol.md.
var stateNames = map[byte]string{
	0x01: "idle",
	0x0A: "at rest for five minutes",
	0x0C: "refused: no water",
	0x0F: "refused: no beans",
	0x10: "brewing (pouring)",
	0x1D: "receiving a recipe",
	0x1E: "awaiting confirmation",
	0x1F: "armed",
	0x22: "starting",
	0x23: "brewing (mid-pour)",
	0x24: "coffee ready",
	0x25: "presets saved",
	0x3B: "brewing",
	0x41: "brew complete, or Auto mode",
	0x43: "saving presets",
}

func stateText(s byte) string {
	name := stateNames[s]
	if name == "" {
		name = "unknown"
	}
	return fmt.Sprintf("state 0x%02X: %s", s, name)
}

const (
	cmdState       = 0x1F57
	cmdWaterWeight = 0x9E4B
	cmdCupWeight   = 0x5015
	cmdPresetSlot  = 0x2CF6
)

// commandNames are the codes this tool sends, which come back as
// acknowledgements.
var commandNames = map[uint16]string{
	0x1FA4: "session start",
	0x1F56: "status handshake",
	0x1FA6: "dose",
	0x1FA8: "0x1FA8 values",
	0x1F41: "recipe",
	0x9E47: "cancel",
}

// stateOf returns the state byte of a state notification.
func stateOf(f protocol.Frame) (byte, bool) {
	if f.Type != protocol.TypeNotify || f.Cmd != cmdState || len(f.Payload) < 2 || f.Payload[0] != 0xC1 {
		return 0, false
	}
	return f.Payload[1], true
}

// weightOf returns the reading of a weight notification, in grams.
func weightOf(f protocol.Frame) (name string, grams float64, ok bool) {
	if f.Type != protocol.TypeNotify || len(f.Payload) != 5 || f.Payload[0] != 0xC1 {
		return "", 0, false
	}
	v := float64(math.Float32frombits(binary.LittleEndian.Uint32(f.Payload[1:])))
	switch f.Cmd {
	case cmdWaterWeight:
		return "water weight", v / 1000, true // sent in milligrams
	case cmdCupWeight:
		return "cup weight", v, true
	}
	return "", 0, false
}

func describe(f protocol.Frame) string {
	if s, ok := stateOf(f); ok {
		return stateText(s)
	}
	if name, grams, ok := weightOf(f); ok {
		return fmt.Sprintf("%s %.1f g", name, grams)
	}
	if f.Cmd == cmdPresetSlot {
		return "preset slot received"
	}
	if name, ok := commandNames[f.Cmd]; ok {
		return fmt.Sprintf("acknowledgement of 0x%04X (%s)", f.Cmd, name)
	}
	return fmt.Sprintf("code 0x%04X (%d)", f.Cmd, f.Cmd)
}
