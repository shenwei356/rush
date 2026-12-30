//go:build linux

package process

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// processPath preserves symlink/.. traversal in the process's own filesystem.
func processPath(dir, path string) string {
	if filepath.IsAbs(path) {
		return dir + "/root" + path
	}
	return dir + "/cwd/" + path
}

// argv[0] can be changed independently of the running executable.
func sameExecutable(dir, path string) bool {
	launch, err := os.Stat(processPath(dir, path))
	if err != nil {
		return false
	}
	exe, err := os.Stat(dir + "/exe")
	return err == nil && os.SameFile(launch, exe)
}

// A prefix match alone cannot distinguish a script from an ordinary argument.
// Linux inserts the interpreter and at most one unsplit shebang argument.
func matchesShebang(path string, args []string) bool {
	// Pin the candidate before opening it for reading. An argument can name
	// a FIFO or device, which must never be consumed by a process scan.
	ref, err := os.OpenFile(path, unix.O_PATH, 0)
	if err != nil {
		return false
	}
	defer ref.Close()
	info, err := ref.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	f, err := os.Open("/proc/self/fd/" + strconv.Itoa(int(ref.Fd())))
	if err != nil {
		return false
	}
	defer f.Close()
	var header [256]byte // Linux BINPRM_BUF_SIZE
	n, _ := f.Read(header[:])
	line, _, _ := strings.Cut(string(header[:n]), "\n")
	if !strings.HasPrefix(line, "#!") {
		return false
	}
	line = strings.Trim(line[2:], " \t")
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		return len(args) == 2 && args[0] == line[:i] && args[1] == strings.TrimLeft(line[i:], " \t")
	}
	return len(args) == 1 && args[0] == line
}

// verifiedLaunchName distinguishes a same-prefix symlink from a changed argv[0].
func verifiedLaunchName(dir, comm, executable, path string) string {
	name := filepath.Base(path)
	if name == executable || !strings.HasPrefix(name, comm) {
		return executable
	}
	// Shells usually leave argv[0] bare for PATH launches. Treat the
	// lookup as a candidate only; the file identity check is authoritative.
	if path == name {
		if resolved, err := exec.LookPath(name); err == nil {
			path = resolved
		}
	}
	if sameExecutable(dir, path) {
		return name
	}
	return executable
}

// linuxProcessName extends a possibly truncated kernel name without trusting
// an unrelated argv[0] or substituting an interpreter for its script.
var linuxProcessName = func(pid int, comm string) (string, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return "", fmt.Errorf("pid out of int32 range: %d", pid)
	}
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	exe, _ := os.Readlink(dir + "/exe")
	name := strings.TrimSuffix(filepath.Base(exe), " (deleted)")
	matchesExe := strings.HasPrefix(name, comm)
	f, err := os.Open(dir + "/cmdline")
	if err != nil {
		if matchesExe {
			return name, nil
		}
		return "", err
	}
	defer f.Close()
	// A script may share its entire kernel prefix with its interpreter.
	// Check only the possible launch paths, even for huge command lines.
	reader := bufio.NewReader(f)
	var args [3]string
	for i := range args {
		arg, err := reader.ReadSlice(0)
		if err != nil {
			if err != io.EOF && err != bufio.ErrBufferFull && !matchesExe {
				return "", err
			}
			break
		}
		args[i] = string(arg[:len(arg)-1])
		if i == 0 {
			continue
		}
		base := filepath.Base(args[i])
		if strings.HasPrefix(base, comm) && sameExecutable(dir, args[0]) &&
			matchesShebang(processPath(dir, args[i]), args[:i]) {
			return base, nil
		}
	}
	if matchesExe {
		return verifiedLaunchName(dir, comm, name, args[0]), nil
	}
	if base := filepath.Base(args[0]); strings.HasPrefix(base, comm) {
		return base, nil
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
