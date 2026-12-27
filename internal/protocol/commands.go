package protocol

// GATT identifiers (docs/protocol.md, "GATT").
const (
	ServiceUUID    = "0000e0ff-3c17-d293-8e48-14fe2e4da212"
	WriteCharUUID  = "0000ffe1-0000-1000-8000-00805f9b34fb" // write without response
	NotifyCharUUID = "0000ffe2-0000-1000-8000-00805f9b34fb"
)

// Command codes (docs/protocol.md, "Commands"). The machine acknowledges a
// command with a notification of the same code.
const (
	cmdSessionStart  uint16 = 0x1FA4
	cmdStatusQuery   uint16 = 0x1F56
	cmdDose          uint16 = 0x1FA6
	cmdCup           uint16 = 0x1FA8 // what its two values mean is unsettled
	cmdRecipe        uint16 = 0x1F41
	cmdRecipeNoGrind uint16 = 0x1F44
	cmdCommit        uint16 = 0x1F42
	cmdStart         uint16 = 0x9E46
	cmdCancel        uint16 = 0x9E47
	cmdPreset        uint16 = 0x2CF6
	cmdMode          uint16 = 0x2CF7
)

// command builds a command whose payload is 01 and then data.
func command(typ byte, cmd uint16, data ...byte) []byte {
	return Encode(Frame{Type: typ, Cmd: cmd, Payload: append([]byte{0x01}, data...)})
}

// StatusQuery is the handshake the machine answers with its information.
func StatusQuery() []byte {
	return command(TypeCommand, cmdStatusQuery)
}

// SessionStart opens a session, after which the machine shows "connected".
func SessionStart() []byte {
	return command(TypeCommand, cmdSessionStart, 0xB9, 0, 0, 0, 0x01, 0, 0, 0)
}

// Commit commits the armed recipe. It can start the water by itself: some
// machines go from commit straight to grinding and pouring.
func Commit() []byte {
	return command(TypeCommand, cmdCommit)
}

// Start starts a committed brew that waits in AwaitingConfirm, and must be sent
// in no other state: sent into a running brew it aborts it.
func Start() []byte {
	return command(TypeCommand, cmdStart)
}

// Cancel aborts a committed or running brew.
func Cancel() []byte {
	return command(TypeCommand, cmdCancel)
}

// SetMode switches the machine to Auto mode, where the dial brews the presets,
// or to Pro mode, where presets can be written.
func SetMode(auto bool) []byte {
	if auto {
		return command(TypeDial, cmdMode, 0x91, 0x32, 0x78, 0x56)
	}
	return command(TypeDial, cmdMode, 0, 0, 0, 0)
}
