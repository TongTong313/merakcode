//go:build !windows

package builtin_test

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
)

func testShellPaths(t *testing.T) builtin.ShellPaths {
	t.Helper()
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	return builtin.ShellPaths{Shell: shell}
}

// watchChildProcess polls for exit because the shell's child is not ours to wait on.
func watchChildProcess(t *testing.T, pid int) func(<-chan time.Time) {
	t.Helper()
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatal(err)
	}
	exited := false
	t.Cleanup(func() {
		if !exited {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return func(deadline <-chan time.Time) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					exited = true
					return
				}
			case <-deadline:
				t.Fatalf("child process %d is still running", pid)
			}
		}
	}
}
