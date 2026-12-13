//go:build windows

package builtin_test

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
)

func testShellPaths(t *testing.T) builtin.ShellPaths {
	t.Helper()
	shell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Fatal(err)
	}
	taskkill, err := exec.LookPath("taskkill.exe")
	if err != nil {
		t.Fatal(err)
	}
	return builtin.ShellPaths{
		Shell:    shell,
		Taskkill: taskkill,
	}
}

// watchChildProcess opens a handle before cancellation so PID reuse cannot hide a leak.
func watchChildProcess(t *testing.T, pid int) func(<-chan time.Time) {
	t.Helper()
	child, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := child.Wait()
		done <- err
	}()
	t.Cleanup(func() { _ = child.Kill() })
	return func(deadline <-chan time.Time) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatalf("child process %d is still running", pid)
		}
	}
}
