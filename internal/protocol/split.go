package protocol

import "encoding/binary"

// Split cuts a Bluetooth packet into the frames joined in it, using each
// frame's length field. Bytes that cannot be cut that way (too short, not a
// frame, or a length that does not fit) are returned as the last element, for
// Decode to reject. It does not check checksums. The elements alias b.
func Split(b []byte) [][]byte {
	var parts [][]byte
	for len(b) > 0 {
		if len(b) < headerLen+crcLen || b[0] != magic {
			return append(parts, b)
		}
		n := uint64(binary.LittleEndian.Uint32(b[5:]))
		if n < headerLen+crcLen || n > uint64(len(b)) {
			return append(parts, b)
		}
		parts = append(parts, b[:n:n])
		b = b[n:]
	}
	return parts
}
