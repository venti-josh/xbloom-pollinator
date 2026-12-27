package probe

import (
	"os"
	"slices"
	"syscall"
	"testing"
)

func TestStopSignalsKeepAnInheritedIgnoreOfHangup(t *testing.T) {
	none := func(os.Signal) bool { return false }
	if got := StopSignals(none); !slices.Contains(got, os.Signal(syscall.SIGHUP)) || !slices.Contains(got, os.Interrupt) || !slices.Contains(got, os.Signal(syscall.SIGTERM)) {
		t.Errorf("StopSignals = %v", got)
	}
	nohup := func(s os.Signal) bool { return s == syscall.SIGHUP }
	if got := StopSignals(nohup); slices.Contains(got, os.Signal(syscall.SIGHUP)) || len(got) != 2 {
		t.Errorf("under nohup StopSignals = %v", got)
	}
}
