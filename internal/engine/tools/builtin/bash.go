package builtin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

const (
	defaultBashTimeoutMS = 30_000
	maxBashTimeoutMS     = 300_000
)

// ShellPaths supplies executable paths without searching the engine's PATH.
type ShellPaths struct {
	Shell    string
	Taskkill string // Optional on Windows. Without it only the shell is killed.
}

type bashArgs struct {
	Command   string `json:"command"`
	Workdir   string `json:"workdir"`
	TimeoutMS int64  `json:"timeout_ms"`
}

// BashTool runs non-interactive commands starting inside a workspace.
type BashTool struct {
	workspace *workspaces.Workspace
	paths     ShellPaths
}

var _ tools.Tool = (*BashTool)(nil)

// NewBashTool requires a workspace and absolute paths for all supplied executables.
func NewBashTool(workspace *workspaces.Workspace, paths ShellPaths) (*BashTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	paths.Shell = strings.TrimSpace(paths.Shell)
	if !filepath.IsAbs(paths.Shell) {
		return nil, errors.New("builtin: shell path must be an absolute path")
	}
	paths.Taskkill = strings.TrimSpace(paths.Taskkill)
	if paths.Taskkill != "" && !filepath.IsAbs(paths.Taskkill) {
		return nil, errors.New("builtin: taskkill path must be an absolute path")
	}
	return &BashTool{
		workspace: workspace,
		paths:     paths,
	}, nil
}

// Definition describes the shell, output limits, and arguments to the caller.
func (b *BashTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "bash",
		Description: "Run a non-interactive shell command starting in the workspace (bash on Unix, PowerShell on Windows). " +
			"Captures combined stdout and stderr, keeping the last 2000 lines or 50 KiB so trailing errors remain visible. " +
			"Timeout defaults to 30000 ms (max 300000 ms). Prefer read, glob, and grep for file inspection.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "description": "Non-empty shell command to execute."
    },
    "workdir": {
      "type": "string",
      "description": "Optional starting directory inside the workspace. Defaults to the workspace root."
    },
    "timeout_ms": {
      "type": "integer",
      "minimum": 0,
      "maximum": 300000,
      "description": "Timeout in milliseconds. Omit or pass 0 for 30000. Values above 300000 are capped at 300000."
    }
  },
  "required": ["command"],
  "additionalProperties": false
}`),
	}
}

// Execute reports command failures as tool results and propagates parent cancellation.
func (b *BashTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[bashArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if strings.TrimSpace(input.Command) == "" {
		return tools.ErrorResult("command must not be empty"), nil
	}
	if input.TimeoutMS < 0 {
		return tools.ErrorResult("timeout_ms must be >= 0, got %d", input.TimeoutMS), nil
	}

	workdir, err := b.resolveWorkdir(input.Workdir)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}

	// Clamp milliseconds before converting to nanoseconds to avoid overflow.
	timeoutMS := min(cmp.Or(input.TimeoutMS, defaultBashTimeoutMS), maxBashTimeoutMS)
	timeout := time.Duration(timeoutMS) * time.Millisecond
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	command := newShellCommand(commandCtx, b.paths, input.Command)
	command.Dir = workdir
	// Bound the wait if a descendant keeps the output pipe open.
	command.WaitDelay = 2 * time.Second

	// A shared writer lets os/exec serialize stdout and stderr on one pipe.
	var output tailBuffer
	command.Stdout = &output
	command.Stderr = &output
	runErr := command.Run()
	commandErr := commandCtx.Err()
	cancel()

	// A canceled or expired parent stops the agent loop, even if the shell also failed.
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	rendered := renderTailOutput(&output)
	// A deadline just after successful completion must not turn success into failure.
	if runErr == nil {
		return tools.TextResult(cmp.Or(rendered, "(command succeeded with no output)")), nil
	}
	if errors.Is(commandErr, context.DeadlineExceeded) {
		return formatBashError(rendered, "command timed out after %s", timeout), nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return formatBashError(rendered, "exit code: %d", exitErr.ExitCode()), nil
	}
	return formatBashError(rendered, "command error: %v", runErr), nil
}

// resolveWorkdir restricts the starting directory, not the shell's later file access.
func (b *BashTool) resolveWorkdir(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return b.workspace.Root(), nil
	}
	workdir, err := b.workspace.ResolvePath(path)
	if err != nil {
		return "", err
	}
	// ResolvePath also accepts missing paths for tools that create files.
	info, err := os.Stat(workdir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("workdir %q does not exist", path)
	}
	if err != nil {
		return "", fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workdir %q is not a directory", path)
	}
	return workdir, nil
}

// formatBashError keeps any captured output ahead of the failure notice.
func formatBashError(rendered, format string, args ...any) tools.Result {
	if rendered == "" {
		return tools.ErrorResult(format, args...)
	}
	return tools.ErrorResult("%s\n%s", rendered, fmt.Sprintf(format, args...))
}

// renderTailOutput reports how much of the original stream is still visible.
func renderTailOutput(buffer *tailBuffer) string {
	truncated := tools.TruncateTail(buffer.text(), tools.TruncateOptions{})
	content := strings.TrimRight(truncated.Content, "\r\n")
	if buffer.totalBytes <= tools.DefaultMaxBytes && !truncated.Truncated {
		return content
	}
	header := fmt.Sprintf(
		"[Output truncated: showing last %d bytes of %d total bytes]",
		len(content),
		buffer.totalBytes,
	)
	if content == "" {
		return header
	}
	return header + "\n" + content
}

// tailBuffer overwrites the oldest bytes in place once the ring fills up.
type tailBuffer struct {
	data       [tools.DefaultMaxBytes]byte
	totalBytes int64
}

// Write always consumes the full chunk so the child can keep writing.
func (tb *tailBuffer) Write(data []byte) (int, error) {
	remaining := data
	for len(remaining) > 0 {
		start := tb.totalBytes % tools.DefaultMaxBytes
		written := copy(tb.data[start:], remaining)
		tb.totalBytes += int64(written)
		remaining = remaining[written:]
	}
	return len(data), nil
}

// text reads the ring in order, starting at the oldest retained byte.
func (tb *tailBuffer) text() string {
	if tb.totalBytes <= tools.DefaultMaxBytes {
		return string(tb.data[:tb.totalBytes])
	}
	start := tb.totalBytes % tools.DefaultMaxBytes
	tail := string(tb.data[start:]) + string(tb.data[:start])
	// The overwritten prefix may include the first byte of a UTF-8 rune.
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return tail
}
