package process

import (
	"os"
	"strconv"
	"testing"
)

func TestLinuxProcessNameRejectsWrappedPID(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("requires a PID wider than int32")
	}
	// Reject wrapped PIDs before inspecting procfs.
	pid := int(int64(os.Getpid()) + 1<<32)
	if name, err := linuxProcessName(pid, "rush"); err == nil {
		t.Fatalf("out-of-range pid %d resolved to %q", pid, name)
	}
}
