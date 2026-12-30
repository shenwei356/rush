//go:build linux

package process

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/shenwei356/rush/internal/testutil"
)

func TestMain(m *testing.M) {
	// Act as a shebang interpreter without relying on a renamed system shell.
	if len(os.Args) == 3 && os.Args[1] == "--test-interpreter" {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		os.Exit(0)
	}
	testutil.SleepMain(m)
}

func TestLinuxScriptAndArgumentNames(t *testing.T) {
	dir := t.TempDir()
	prefix := fmt.Sprintf("r%014x", time.Now().UnixNano()&0xffffffffffffff)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	interpreter := dir + "/" + prefix + "-interpreter"
	if err := os.WriteFile(interpreter, data, 0700); err != nil {
		t.Fatal(err)
	}
	script := dir + "/" + prefix + "-script"
	if err := os.WriteFile(script, []byte("#!"+interpreter+" --test-interpreter\n"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := testutil.NamedTestBinary(t, dir, prefix+"-alias")
	logFile := dir + "/" + prefix + ".log"
	if err := os.WriteFile(logFile, []byte("data"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, argv0, argument, pattern string
		want                           bool
	}{
		{"script", "", script, prefix + "-script", true},
		{"ordinary argument", exe, logFile, prefix + ".log", false},
		{"changed argv0", interpreter, script, prefix + "-script", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(tc.argument)
			if tc.argv0 != "" {
				// Even a real script can be an argument to a different executable.
				cmd = exec.Command(alias, "--test-interpreter", tc.argument)
				cmd.Args[0] = tc.argv0
			}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			if found, err := HasProcessName(t.Context(), tc.pattern); err != nil || found != tc.want {
				t.Fatalf("script match=%t, err=%v, want %t", found, err, tc.want)
			}
		})
	}
}

func TestProcessNameOfLongScript(t *testing.T) {
	prefix := fmt.Sprintf("r%014x", time.Now().UnixNano()&0xffffffffffffff)
	for _, suffix := range []string{"", "-script"} {
		name := prefix + suffix
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/" + name
			// Block in a shell builtin so the script keeps its original PID.
			if err := os.WriteFile(path, []byte("#!/bin/sh -e\nread line\n"), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path, prefix+"-argument")
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			for _, re := range []bool{false, true} {
				pattern := name
				if re {
					pattern = "^" + name + "$"
				}
				m, err := NewNameMatcher(pattern, re)
				if err != nil {
					t.Fatal(err)
				}
				if found, err := m.Exists(t.Context()); err != nil || !found {
					t.Errorf("script %q not found: %v", pattern, err)
				}
			}
		})
	}
}

func TestHasProcessNameLongNamesAndZombies(t *testing.T) {
	name := fmt.Sprintf("rush-name-%x-worker", time.Now().UnixNano())
	path := testutil.NamedTestBinary(t, t.TempDir(), name)
	cmd := exec.Command(path, "--test-sleep=30s")
	testutil.StartSleeper(t, cmd)
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for _, test := range []struct {
		name string
		want bool
	}{{name, true}, {name[:15], false}, {name + "extra", false}} {
		got, err := HasProcessName(context.Background(), test.name)
		if err != nil || got != test.want {
			t.Fatalf("HasProcessName(%q)=%t, %v; want %t", test.name, got, err, test.want)
		}
	}
	for _, test := range []struct {
		pattern string
		want    bool
	}{
		{regexp.QuoteMeta(name[15:]) + "$", true},
		{"^" + regexp.QuoteMeta(name[:15]) + "$", false},
	} {
		matcher, err := NewNameMatcher(test.pattern, true)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := matcher.Exists(context.Background()); err != nil || got != test.want {
			t.Fatalf("pattern %q: found=%t, err=%v; want %t", test.pattern, got, err, test.want)
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p, err := readLinuxProcess(cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if p.zombie {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not become a zombie")
		}
		time.Sleep(time.Millisecond)
	}
	if got, err := HasProcessName(context.Background(), name); err != nil || got {
		t.Fatalf("zombie counted as a running process: %t, %v", got, err)
	}
}
