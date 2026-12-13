package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

func newBash(t *testing.T) (*workspaces.Workspace, *builtin.BashTool) {
	t.Helper()
	workspace := newWorkspace(t)
	return workspace, newBashWithPaths(t, workspace, testShellPaths(t))
}

func newBashWithPaths(
	t *testing.T,
	workspace *workspaces.Workspace,
	paths builtin.ShellPaths,
) *builtin.BashTool {
	t.Helper()
	shell, err := builtin.NewBashTool(workspace, paths)
	if err != nil {
		t.Fatal(err)
	}
	return shell
}

func platformCommand(unix, windows string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return unix
}

func shellQuote(path string) string {
	escape := platformCommand("'\\''", "''")
	return "'" + strings.ReplaceAll(path, "'", escape) + "'"
}

func bashArguments(t *testing.T, command, workdir string) json.RawMessage {
	t.Helper()
	input := map[string]string{"command": command}
	if workdir != "" {
		input["workdir"] = workdir
	}
	args, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func runBash(t *testing.T, shell *builtin.BashTool, command string) tools.Result {
	t.Helper()
	got, err := shell.Execute(t.Context(), bashArguments(t, command, ""))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestBashEcho(t *testing.T) {
	_, shell := newBash(t)
	if got := runBash(t, shell, "echo hello"); got != tools.TextResult("hello") {
		t.Fatalf("echo: %+v", got)
	}
}

func TestBashSilentSuccess(t *testing.T) {
	_, shell := newBash(t)
	got := runBash(t, shell, "exit 0")
	if got != tools.TextResult("(command succeeded with no output)") {
		t.Fatalf("silent command: %+v", got)
	}
}

func TestBashExitCodeWithStderr(t *testing.T) {
	_, shell := newBash(t)
	command := platformCommand(
		"echo started; echo failure >&2; exit 3",
		"echo started; [Console]::Error.WriteLine('failure'); exit 3",
	)
	got := runBash(t, shell, command)
	if !got.IsError || strings.ReplaceAll(got.Output, "\r\n", "\n") != "started\nfailure\nexit code: 3" {
		t.Fatalf("failed command: %+v", got)
	}
}

func TestBashWorkdir(t *testing.T) {
	workspace, shell := newBash(t)
	sub := filepath.Join(workspace.Root(), "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	command := platformCommand("pwd", "(Get-Location).Path")
	for _, directory := range []string{"", "sub"} {
		got, err := shell.Execute(t.Context(), bashArguments(t, command, directory))
		if err != nil || got.IsError {
			t.Fatalf("workdir %q: %+v, %v", directory, got, err)
		}
		actual, err := filepath.EvalSymlinks(got.Output)
		want := filepath.Join(workspace.Root(), directory)
		if err != nil || actual != want {
			t.Errorf("workdir %q: got %q, %v, want %q", directory, actual, err, want)
		}
	}
}

func TestBashRejectsInvalidWorkdir(t *testing.T) {
	workspace, shell := newBash(t)
	writeFile(t, workspace, "note.txt", "text")
	probe := filepath.Join(workspace.Root(), "started")
	check := func(t *testing.T, directory, reason string) {
		t.Helper()
		args := bashArguments(t, "echo started > "+shellQuote(probe), directory)
		got, err := shell.Execute(t.Context(), args)
		if err != nil || !got.IsError || !strings.Contains(got.Output, reason) {
			t.Errorf("workdir %q: got %+v, %v, want %q", directory, got, err, reason)
		}
		requireMissing(t, probe)
	}
	check(t, "../escape", "outside workspace")
	check(t, "missing", "does not exist")
	check(t, "note.txt", "not a directory")
	t.Run("OutsideSymlink", func(t *testing.T) {
		if err := os.Symlink(t.TempDir(), filepath.Join(workspace.Root(), "link")); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		check(t, "link", "outside workspace")
	})
}

func TestBashByteLimit(t *testing.T) {
	_, shell := newBash(t)
	command := platformCommand(
		"printf 'HEAD_NOISE%0150000dFINAL_ERROR_MARKER' 0",
		"[Console]::Write('HEAD_NOISE' + ('0' * 150000) + 'FINAL_ERROR_MARKER')",
	)
	got := runBash(t, shell, command)
	header, body, _ := strings.Cut(got.Output, "\n")
	if got.IsError || header != "[Output truncated: showing last 51200 bytes of 150028 total bytes]" ||
		body != strings.Repeat("0", 51_182)+"FINAL_ERROR_MARKER" {
		t.Fatalf("unexpected tail (%d bytes): %.90s", len(got.Output), got.Output)
	}
}

func TestBashUTF8Tail(t *testing.T) {
	_, shell := newBash(t)
	command := platformCommand(
		"printf HEAD_NOISE; printf '中%.0s' {1..25000}; printf FINAL_ERROR_MARKER",
		"[Console]::Write('HEAD_NOISE' + ('中' * 25000) + 'FINAL_ERROR_MARKER')",
	)
	got := runBash(t, shell, command)
	header, body, _ := strings.Cut(got.Output, "\n")
	// The byte limit lands on the second byte of a three-byte rune.
	if got.IsError || !utf8.ValidString(got.Output) ||
		header != "[Output truncated: showing last 51198 bytes of 75028 total bytes]" ||
		body != strings.Repeat("中", 17_060)+"FINAL_ERROR_MARKER" {
		t.Fatalf("unexpected UTF-8 tail (%d bytes): %.90q", len(got.Output), got.Output)
	}
}

func TestBashLineLimit(t *testing.T) {
	_, shell := newBash(t)
	command := platformCommand(
		"printf 'line-%s\\n' {1..2500}",
		"1..2500 | ForEach-Object { 'line-' + $_ }",
	)
	got := runBash(t, shell, command)
	header, body, _ := strings.Cut(got.Output, "\n")
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if got.IsError || !strings.HasPrefix(header, "[Output truncated:") || len(lines) != 2000 {
		t.Fatalf("unexpected header %q or line count %d", header, len(lines))
	}
	for i, line := range lines {
		if want := fmt.Sprintf("line-%d", 501+i); line != want {
			t.Fatalf("got %q, want %q", line, want)
		}
	}
}

func TestBashTimeout(t *testing.T) {
	_, shell := newBash(t)
	command := platformCommand("exec sleep 3", "Start-Sleep -Seconds 3")
	args := fmt.Sprintf(`{"command":%q,"timeout_ms":200}`, command)
	got, err := shell.Execute(t.Context(), json.RawMessage(args))
	if err != nil || !got.IsError || !strings.Contains(got.Output, "command timed out after 200ms") {
		t.Fatalf("command timeout: %+v, %v", got, err)
	}
}

func TestBashClampsTimeoutBeforeConversion(t *testing.T) {
	_, shell := newBash(t)
	args := json.RawMessage(`{"command":"echo ok","timeout_ms":9223372036855}`)
	got, err := shell.Execute(t.Context(), args)
	if err != nil || got != tools.TextResult("ok") {
		t.Fatalf("large timeout: %+v, %v", got, err)
	}
}

func TestBashCanceledBeforeStart(t *testing.T) {
	workspace, shell := newBash(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := shell.Execute(ctx, json.RawMessage(`{"command":"echo started > started"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Errorf("already canceled: %+v, %v", got, err)
	}
	requireMissing(t, filepath.Join(workspace.Root(), "started"))
}

func TestBashCanceledWhileRunning(t *testing.T) {
	workspace, shell := newBash(t)
	command := platformCommand(
		"echo ready > ready; exec sleep 15",
		"echo ready > ready; Start-Sleep -Seconds 15",
	)
	cancelAndCheck := startBash(t, shell, command, filepath.Join(workspace.Root(), "ready"))
	cancelAndCheck(time.After(2 * time.Second))
}

// startBash waits for the command's own readiness signal before allowing cancellation.
func startBash(t *testing.T, shell *builtin.BashTool, command, marker string) func(<-chan time.Time) {
	t.Helper()
	args := bashArguments(t, command, "")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan struct{})
	var got tools.Result
	var err error
	go func() {
		defer close(done)
		got, err = shell.Execute(ctx, args)
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	readyDeadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-done:
			t.Fatalf("command ended before cancellation: %+v, %v", got, err)
		case <-readyDeadline:
			t.Fatalf("command did not create %s", marker)
		case <-ticker.C:
		}
	}
	return func(deadline <-chan time.Time) {
		t.Helper()
		cancel()
		select {
		case <-done:
			if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
				t.Errorf("running command canceled: %+v, %v", got, err)
			}
		case <-deadline:
			t.Fatal("command did not return after cancellation")
		}
	}
}

// buildBashHelper avoids depending on PowerShell startup time for partial output.
func buildBashHelper(t *testing.T) string {
	t.Helper()
	const program = `package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) == 1 {
		return
	}
	if os.Args[1] == "sleep" {
		path := os.Args[2]
		if err := os.WriteFile(path+".tmp", []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
			panic(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			panic(err)
		}
	} else {
		fmt.Println("before timeout")
	}
	time.Sleep(30 * time.Second)
}
`
	directory := t.TempDir()
	source := filepath.Join(directory, "main.go")
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "shell helper.exe")
	if output, err := exec.Command("go", "build", "-o", executable, source).CombinedOutput(); err != nil {
		t.Fatalf("build shell helper: %v\n%s", err, output)
	}
	// On Windows the first launch of a new executable can exceed the test deadline.
	if err := exec.Command(executable).Run(); err != nil {
		t.Fatal(err)
	}
	return executable
}

func TestBashProcesses(t *testing.T) {
	helper := buildBashHelper(t)

	t.Run("TimeoutKeepsOutput", func(t *testing.T) {
		shell := newBashWithPaths(t, newWorkspace(t), builtin.ShellPaths{Shell: helper})
		args := json.RawMessage(`{"command":"wait","timeout_ms":250}`)
		got, err := shell.Execute(t.Context(), args)
		if err != nil || !got.IsError || got.Output != "before timeout\ncommand timed out after 250ms" {
			t.Fatalf("partial output: %+v, %v", got, err)
		}
	})

	t.Run("CancelKillsChild", func(t *testing.T) {
		workspace, shell := newBash(t)
		marker := filepath.Join(workspace.Root(), "child.pid")
		invocation := shellQuote(helper) + " sleep " + shellQuote(marker)
		// Keep bash from replacing itself with the child via exec.
		command := platformCommand(invocation+"; echo done", "& "+invocation)
		cancelAndCheck := startBash(t, shell, command, marker)
		data, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil || pid <= 0 {
			t.Fatalf("invalid child PID: %q", data)
		}
		checkExit := watchChildProcess(t, pid)
		// Both the shell and its child must exit within the same cancellation window.
		deadline := time.After(2 * time.Second)
		cancelAndCheck(deadline)
		checkExit(deadline)
	})
}

func TestBashThroughPool(t *testing.T) {
	_, shell := newBash(t)
	pool := tools.NewPool()
	if err := pool.Register(shell); err != nil {
		t.Fatal(err)
	}
	definition := shell.Definition()
	if definition.Name != "bash" {
		t.Fatalf("name = %q", definition.Name)
	}
	for _, term := range []string{"PowerShell", "2000 lines", "50 KiB", "30000 ms", "read", "glob", "grep"} {
		if !strings.Contains(definition.Description, term) {
			t.Errorf("missing %q in bash description", term)
		}
	}
	var schema struct {
		Type                 string
		Required             []string
		AdditionalProperties *bool
		Properties           map[string]struct {
			Type        string
			Description string
			Minimum     *int
			Maximum     int
		}
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || !slices.Equal(schema.Required, []string{"command"}) ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 3 {
		t.Fatalf("unexpected bash schema: %s", definition.Parameters)
	}
	for name, want := range map[string]string{
		"command":    "string",
		"workdir":    "string",
		"timeout_ms": "integer",
	} {
		if field := schema.Properties[name]; field.Type != want || field.Description == "" {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
	timeout := schema.Properties["timeout_ms"]
	if timeout.Minimum == nil || *timeout.Minimum != 0 || timeout.Maximum != 300_000 {
		t.Fatalf("unexpected timeout limits: %+v", timeout)
	}
	got, err := pool.Execute(t.Context(), "bash", json.RawMessage(`{"command":"echo ok","timeout_ms":0}`))
	if err != nil || got != tools.TextResult("ok") {
		t.Fatalf("pool.Execute: %+v, %v", got, err)
	}
}

func TestNewBashToolRequiresWorkspace(t *testing.T) {
	if _, err := builtin.NewBashTool(nil, testShellPaths(t)); err == nil {
		t.Fatal("accepted a nil workspace")
	}
}

func TestNewBashToolRequiresAbsolutePaths(t *testing.T) {
	workspace := newWorkspace(t)
	shell := testShellPaths(t).Shell
	for _, paths := range []builtin.ShellPaths{
		{},
		{Shell: "  "},
		{Shell: "bash"},
		{Shell: "./powershell.exe"},
		{
			Shell:    shell,
			Taskkill: "taskkill",
		},
	} {
		if _, err := builtin.NewBashTool(workspace, paths); err == nil {
			t.Errorf("accepted invalid executable paths %+v", paths)
		}
	}
	tool := newBashWithPaths(t, workspace, builtin.ShellPaths{
		Shell:    " " + shell + " ",
		Taskkill: " " + filepath.Join(workspace.Root(), "taskkill.exe") + " ",
	})
	if got := runBash(t, tool, "echo ok"); got != tools.TextResult("ok") {
		t.Fatalf("padded shell path: %+v", got)
	}
}

func TestBashInvalidArguments(t *testing.T) {
	_, shell := newBash(t)
	for args, reason := range map[string]string{
		`{"command":"  \t"}`:                    "command must not be empty",
		`{"command":"echo ok","timeout_ms":-1}`: "timeout_ms must be >= 0",
		`{"command":`:                           "invalid tool arguments",
	} {
		got, err := shell.Execute(t.Context(), json.RawMessage(args))
		if err != nil || !got.IsError || !strings.Contains(got.Output, reason) {
			t.Errorf("args %s: got %+v, %v, want %q", args, got, err, reason)
		}
	}
}

func TestBashStartFailure(t *testing.T) {
	workspace := newWorkspace(t)
	shell := newBashWithPaths(t, workspace, builtin.ShellPaths{
		Shell: filepath.Join(workspace.Root(), "missing.exe"),
	})
	got := runBash(t, shell, "echo hello")
	if !got.IsError || !strings.HasPrefix(got.Output, "command error:") {
		t.Fatalf("missing shell: %+v", got)
	}
}
