//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shenwei356/rush/internal/testutil"
	"github.com/shenwei356/rush/process"
)

func TestMain(m *testing.M) {
	// Multicall implementations of cat may reject a custom executable name.
	if len(os.Args) == 2 && os.Args[1] == "--test-producer" {
		if _, err := os.Stdout.WriteString(producerPayload()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	testutil.SleepMain(m)
}

func producerPayload() string {
	return strings.Repeat("0123456789abcdef", 1<<17) + "|last"
}

func TestProcessWaitBeforeAllJobs(t *testing.T) {
	for _, test := range []struct {
		appear, regexp bool
	}{{true, false}, {false, false}, {true, true}, {false, true}} {
		t.Run(fmt.Sprintf("appear=%t/regexp=%t", test.appear, test.regexp), func(t *testing.T) {
			dir := t.TempDir()
			name := fmt.Sprintf("rush-wait-%x-worker", time.Now().UnixNano())
			worker := testutil.NamedTestBinary(t, dir, name)
			startWorker := func() *exec.Cmd {
				p := exec.Command(worker, "--test-sleep=30s")
				testutil.StartSleeper(t, p)
				t.Cleanup(func() { _ = p.Process.Kill(); _ = p.Wait() })
				return p
			}
			flag := "--wait-for-process"
			pattern := name
			var matchFlags []string
			var first, second *exec.Cmd
			if !test.appear {
				flag = "--wait-for-process-exit"
				first, second = startWorker(), startWorker()
			}
			if test.regexp {
				flag = "-W"
				if !test.appear {
					flag = "-w"
				}
				pattern = regexp.QuoteMeta(name[15:]) + "$"
				matchFlags = []string{"-R"}
			}
			output, journal := filepath.Join(dir, "output"), filepath.Join(dir, "journal")
			if err := os.WriteFile(output, []byte("preserved"), 0600); err != nil {
				t.Fatal(err)
			}
			// Jobs reuse the watched name: after the initial release they must
			// run normally, without reapplying the disappearance condition.
			command := shellQuote(worker) + " --test-sleep=100ms && echo {}"
			args := append(matchFlags, "--verbose", flag, pattern, "-u", "0.1", "-U", "0.1", "-k", "-j", "2", "-c", "-C", journal, "-o", output, command)
			cmd := rushTestCommand(t, "1\n2\n3\n", args...)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			waitForProcessWaitNotice(t, cmd)
			assertUntouched := func() {
				t.Helper()
				if data, err := os.ReadFile(output); err != nil || string(data) != "preserved" {
					t.Fatalf("output changed while waiting: %q, %v", data, err)
				}
				if _, err := os.Stat(journal); !os.IsNotExist(err) {
					t.Fatalf("journal created while waiting: %v", err)
				}
			}
			time.Sleep(150 * time.Millisecond)
			assertUntouched()
			if test.appear {
				startWorker()
			} else {
				_ = first.Process.Kill()
				_ = first.Wait()
				time.Sleep(1100 * time.Millisecond)
				assertUntouched()
				_ = second.Process.Kill()
				_ = second.Wait()
			}
			waitForStartedRush(t, cmd, 5*time.Second)
			if cmd.ProcessState.ExitCode() != 0 {
				t.Fatalf("rush failed: %v, %s", cmd.ProcessState, cmd.Stderr)
			}
			if data, err := os.ReadFile(output); err != nil || normalizedLines(string(data)) != "1\n2\n3" {
				t.Fatalf("jobs did not run after release: %q, %v", data, err)
			}
		})
	}
}

func TestProcessWaitDrainsWatchedProducer(t *testing.T) {
	dir := t.TempDir()
	name := fmt.Sprintf("rush-producer-%x", time.Now().UnixNano())
	if err := os.WriteFile(dir+"/side", []byte("side|"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	producer := exec.Command(testutil.NamedTestBinary(t, dir, name), "--test-producer")
	producer.Stdout, producer.Stderr = writer, os.Stderr
	if err := producer.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if producer.ProcessState == nil {
			_ = producer.Process.Kill()
			_ = producer.Wait()
		}
	}()

	// Verify the writer is blocked and visible to -w before starting rush.
	waitForFullOutputPipe(t, writer.Fd())
	_ = writer.Close()
	if found, err := process.HasProcessName(t.Context(), name); err != nil || !found {
		t.Fatalf("watched producer %q not found: %v", name, err)
	}
	cmd := rushTestCommand(t, "", "-w", name, "-u", "0.01", "-i", dir+"/side", "-i", "-", "-i", dir+"/side",
		"-D", "|", "-n", "4", "--pipe", "cat")
	cmd.Stdin = reader
	waitForRush(t, cmd, 5*time.Second)
	_ = reader.Close()
	if err := producer.Wait(); err != nil {
		t.Fatalf("watched producer failed: %v", err)
	}
	got := fmt.Sprint(cmd.Stdout)
	if cmd.ProcessState.ExitCode() != 0 || got != "side|"+producerPayload()+"|side|" {
		t.Fatalf("exit=%d bytes=%d stderr=%s", cmd.ProcessState.ExitCode(), len(got), cmd.Stderr)
	}
}

func TestProcessWaitDrainsBeforeAppearance(t *testing.T) {
	name := fmt.Sprintf("rush-after-input-%x", time.Now().UnixNano())
	worker := testutil.NamedTestBinary(t, t.TempDir(), name)
	// The watched process can only appear once the producer has finished.
	producer := exec.Command("sh", "-c", `"$1" --test-producer && exec "$2" --test-sleep=30s >/dev/null`,
		"sh", os.Args[0], worker)
	reader, err := producer.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := producer.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = producer.Process.Kill(); _ = producer.Wait() }()
	cmd := rushTestCommand(t, "", "-W", name, "-u", "0.01", "--pipe", "cat")
	cmd.Stdin = reader
	waitForRush(t, cmd, 6*time.Second)
	if cmd.ProcessState.ExitCode() != 0 || fmt.Sprint(cmd.Stdout) != producerPayload() {
		t.Fatalf("exit=%d stderr=%s", cmd.ProcessState.ExitCode(), cmd.Stderr)
	}
}

func TestProcessWaitUnlinkedFIFO(t *testing.T) {
	path := t.TempDir() + "/input"
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := rushTestCommand(t, "", "-w", "rush-absent-test-worker", "-i", path, "echo {}")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	waitForOpenPath(t, cmd.Process.Pid, path, 2*time.Second)
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Both ends remain usable after the producer unlinks its temporary FIFO.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("one\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	waitForStartedRush(t, cmd, 5*time.Second)
	if cmd.ProcessState.ExitCode() != 0 || fmt.Sprint(cmd.Stdout) != "one\n" {
		t.Fatalf("exit=%d stdout=%s stderr=%s", cmd.ProcessState.ExitCode(), cmd.Stdout, cmd.Stderr)
	}
}

func TestProcessWaitReverseFIFOOrder(t *testing.T) {
	dir := t.TempDir()
	first, second := dir+"/first", dir+"/second"
	for _, path := range []string{first, second} {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A single producer opens the pipes in reverse order. Repeated stdin
	// must still be consumed by its first occurrence.
	writer := exec.Command("sh", "-c", `echo second >"$2" && echo first >"$1"`, "sh", first, second)
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Process.Kill(); _ = writer.Wait() }()
	cmd := rushTestCommand(t, "stdin\n", "-w", "rush-absent-test-worker",
		"-i", "-", "-i", first, "-i", "-", "-i", second, "-n", "3", "--pipe", "cat")
	waitForRush(t, cmd, 5*time.Second)
	if cmd.ProcessState.ExitCode() != 0 || fmt.Sprint(cmd.Stdout) != "stdin\nfirst\nsecond\n" {
		t.Fatalf("exit=%d stdout=%s stderr=%s", cmd.ProcessState.ExitCode(), cmd.Stdout, cmd.Stderr)
	}
}

func TestProcessWaitInterrupt(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		output := filepath.Join(t.TempDir(), "output")
		cmd := rushTestCommand(t, "x\n", "--verbose", "--wait-for-process", "rush-nonexistent-test-worker", "-o", output, "echo executed")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		waitForProcessWaitNotice(t, cmd)
		if err := cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		waitForStartedRush(t, cmd, 3*time.Second)
		if got := cmd.ProcessState.ExitCode(); got != terminationStatus(sig) {
			t.Fatalf("signal %s: exit=%d, stderr=%s", sig, got, cmd.Stderr)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Fatalf("interrupt created output: %v", err)
		}
	}
}

// waitForProcessWaitNotice observes readiness after the signal handler is installed.
func waitForProcessWaitNotice(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(fmt.Sprint(cmd.Stderr), "waiting for process") {
		if time.Now().After(deadline) {
			t.Fatalf("rush did not start waiting: %s", cmd.Stderr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestProcessWaitRechecksStderr(t *testing.T) {
	for _, role := range []string{"input", "journal"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			fifo, target := dir+"/fifo", dir+"/"+role
			if err := syscall.Mkfifo(fifo, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, nil, 0600); err != nil {
				t.Fatal(err)
			}
			diag, err := os.Create(dir + "/diag")
			if err != nil {
				t.Fatal(err)
			}
			defer diag.Close()
			args := []string{"-w", "rush-absent-test-worker", "-i", fifo}
			if role == "input" {
				args = append(args, "-i", target)
			} else {
				args = append(args, "-c", "-C", target)
			}
			cmd := rushTestCommand(t, "", append(args, "echo error >&2")...)
			cmd.Stderr = diag
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			// The open FIFO pins the wait between initial validation and release.
			waitForOpenPath(t, cmd.Process.Pid, fifo, 2*time.Second)
			if err := os.Rename(diag.Name(), target); err != nil {
				t.Fatal(err)
			}
			writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = writer.WriteString("x\n")
			_ = writer.Close()
			if err != nil {
				t.Fatal(err)
			}
			waitForStartedRush(t, cmd, 5*time.Second)
			if cmd.ProcessState.Success() || !strings.Contains(fmt.Sprint(cmd.Stdout), "stderr and ") {
				t.Fatalf("expected stderr alias error, got %v stdout=%s", cmd.ProcessState, cmd.Stdout)
			}
			if data, err := os.ReadFile(target); err != nil || len(data) != 0 {
				t.Fatalf("%s changed: %q, %v", role, data, err)
			}
		})
	}
}
