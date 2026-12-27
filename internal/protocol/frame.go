// Package protocol turns commands into the bytes the xBloom Studio takes over
// Bluetooth, and its notifications back into frames. It does no I/O.
// docs/protocol.md describes the protocol and where each fact comes from.
package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Frame types.
const (
	TypeCommand byte = 0x01 // host to machine
	TypeDial    byte = 0x02 // host to machine: dial presets and mode
	TypeNotify  byte = 0x07 // machine to host
)

// Frame is one message in either direction. A notification's payload starts
// with its marker byte (usually 0xC1).
type Frame struct {
	Type    byte
	Cmd     uint16
	Payload []byte
}

var (
	ErrShort    = errors.New("protocol: frame is incomplete")
	ErrChecksum = errors.New("protocol: checksum does not match")
	ErrHeader   = errors.New("protocol: not a frame header")
)

const (
	magic       = 0x58
	fromHost    = 0x01
	fromMachine = 0x02

	headerLen = 9 // magic, direction, type, command, length
	crcLen    = 2
)

// Encode returns the bytes of f.
func Encode(f Frame) []byte {
	direction := byte(fromHost)
	if f.Type == TypeNotify {
		direction = fromMachine
	}
	b := []byte{magic, direction, f.Type}
	b = binary.LittleEndian.AppendUint16(b, f.Cmd)
	b = binary.LittleEndian.AppendUint32(b, uint32(headerLen+len(f.Payload)+crcLen))
	b = append(b, f.Payload...)
	return binary.LittleEndian.AppendUint16(b, crc16(b))
}

// Decode parses exactly one frame. Bytes beyond the frame's declared length are
// an ErrHeader, so a caller given several joined notifications must split them
// by length first. The payload does not alias b.
func Decode(b []byte) (Frame, error) {
	if len(b) < headerLen+crcLen {
		return Frame{}, ErrShort
	}
	direction, typ := b[1], b[2]
	known := direction == fromHost && (typ == TypeCommand || typ == TypeDial) ||
		direction == fromMachine && typ == TypeNotify
	if b[0] != magic || !known {
		return Frame{}, ErrHeader
	}
	switch n := binary.LittleEndian.Uint32(b[5:]); {
	case n < headerLen+crcLen:
		return Frame{}, ErrHeader
	case uint64(n) > uint64(len(b)):
		return Frame{}, ErrShort
	case uint64(n) < uint64(len(b)):
		return Frame{}, ErrHeader
	}
	body := b[:len(b)-crcLen]
	if crc16(body) != binary.LittleEndian.Uint16(b[len(body):]) {
		return Frame{}, ErrChecksum
	}
	return Frame{Type: typ, Cmd: binary.LittleEndian.Uint16(b[3:]), Payload: bytes.Clone(body[headerLen:])}, nil
}
