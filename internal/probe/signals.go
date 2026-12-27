package probe

import (
	"os"
	"syscall"
)

// StopSignals are the signals that should end a command tidily. A hangup is
// one, unless the program was started ignoring it, as nohup does; pass
// signal.Ignored.
func StopSignals(ignored func(os.Signal) bool) []os.Signal {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}
