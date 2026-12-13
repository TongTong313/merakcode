//go:build !windows

package builtin

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// newShellCommand isolates the shell and its descendants in their own process group.
func newShellCommand(ctx context.Context, paths ShellPaths, script string) *exec.Cmd {
	command := exec.CommandContext(ctx, paths.Shell, "-c", script)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		// Preserve a successful exit if the group disappeared before cancellation.
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return command
}
