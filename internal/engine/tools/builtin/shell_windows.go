//go:build windows

package builtin

import (
	"context"
	"os/exec"
	"strconv"
)

// A host without a console can reject changes to the console encoding.
const utf8Setup = "try { [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false) } catch {}; " +
	"$OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n"

// newShellCommand starts non-interactive PowerShell and cancels its tree when possible.
func newShellCommand(ctx context.Context, paths ShellPaths, script string) *exec.Cmd {
	command := exec.CommandContext(
		ctx,
		paths.Shell,
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		utf8Setup+script,
	)
	// CommandContext already kills the shell when no tree killer is configured.
	if paths.Taskkill == "" {
		return command
	}
	command.Cancel = func() error {
		kill := exec.Command(
			paths.Taskkill,
			"/T",
			"/F",
			"/PID",
			strconv.Itoa(command.Process.Pid),
		)
		if err := kill.Run(); err != nil {
			return command.Process.Kill()
		}
		return nil
	}
	return command
}
