package protocol

// GATT identifiers (docs/protocol.md, "GATT").
const (
	ServiceUUID    = "0000e0ff-3c17-d293-8e48-14fe2e4da212"
	WriteCharUUID  = "0000ffe1-0000-1000-8000-00805f9b34fb" // write without response
	NotifyCharUUID = "0000ffe2-0000-1000-8000-00805f9b34fb"
)

const (
	cmdSessionStart uint16 = 0x1FA4
	cmdStatusQuery  uint16 = 0x1F56
)

// StatusQuery is the handshake the machine answers with its information.
func StatusQuery() []byte {
	return Encode(Frame{Type: TypeCommand, Cmd: cmdStatusQuery, Payload: []byte{0x01}})
}

// SessionStart opens a session, after which the machine shows "connected".
func SessionStart() []byte {
	return Encode(Frame{Type: TypeCommand, Cmd: cmdSessionStart, Payload: []byte{0x01, 0xB9, 0, 0, 0, 0x01, 0, 0, 0}})
}
