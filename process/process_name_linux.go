//go:build linux

package process

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// linuxProcessName extends a possibly truncated kernel name without trusting
// an unrelated argv[0] or substituting an interpreter for its script.
var linuxProcessName = func(pid int, comm string) (string, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return "", fmt.Errorf("pid out of int32 range: %d", pid)
	}
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	// The executable is independent of argv[0], even after exec -a.
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
		name := strings.TrimSuffix(filepath.Base(exe), " (deleted)")
		if strings.HasPrefix(name, comm) {
			return name, nil
		}
	}

	// A symlink can supply argv[0]. For a shebang, Linux inserts the
	// interpreter and at most one optional argument before the script path.
	data, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return "", err
	}
	for i := 0; i < 3 && len(data) > 0; i++ {
		arg, rest, _ := bytes.Cut(data, []byte{0})
		name := filepath.Base(string(arg))
		if strings.HasPrefix(name, comm) {
			return name, nil
		}
		data = rest
	}
	return comm, nil
}

// fullPlatformProcessName resolves a full name without accepting a recycled PID.
func fullPlatformProcessName(p platformProcess) (string, error) {
	// /proc/PID/stat truncates comm to 15 bytes.
	if len(p.name) < 15 {
		return p.name, nil
	}
	name, err := linuxProcessName(p.pid, p.name)
	if err != nil {
		if _, lookupErr := lookupPlatformProcess(p.pid); unixProcessGone(lookupErr) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	current, err := lookupPlatformProcess(p.pid)
	if err != nil {
		return "", err
	}
	if current.identity != p.identity {
		return "", fmt.Errorf("process identity changed for pid %d", p.pid)
	}
	return name, nil
}
