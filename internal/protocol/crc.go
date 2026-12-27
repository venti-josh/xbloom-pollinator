package protocol

// crc16 is CRC-16/KERMIT, the checksum at the end of every frame
// (docs/protocol.md, "Checksum").
func crc16(b []byte) uint16 {
	var crc uint16
	for _, c := range b {
		crc ^= uint16(c)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x8408
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}
