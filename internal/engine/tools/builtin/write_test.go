package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

func newWriter(t *testing.T, workspace *workspaces.Workspace) *builtin.WriteTool {
	t.Helper()
	writer, err := builtin.NewWriteTool(workspace)
	if err != nil {
		t.Fatal(err)
	}
	return writer
}

func write(t *testing.T, writer *builtin.WriteTool, path, content string) tools.Result {
	t.Helper()
	args, err := json.Marshal(map[string]string{
		"path":    path,
		"content": content,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := writer.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func requireContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s: unexpected file content (%d bytes, want %d)", path, len(got), len(want))
	}
}

func requireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %q to be absent, got %v", path, err)
	}
}

func TestWriteCreatesNestedFile(t *testing.T) {
	workspace := newWorkspace(t)
	const name = "nested/dir/hello.txt"
	const content = "hello\r\n界\n"
	got := write(t, newWriter(t, workspace), name, content)
	if got.IsError || got.Output != "created nested/dir/hello.txt (2 lines, 11 bytes)" {
		t.Fatalf("unexpected summary: %+v", got)
	}
	path := filepath.Join(workspace.Root(), name)
	requireContent(t, path, content)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected directory contents: %v, %v", entries, err)
	}
	if err := workspace.CheckEditable(name); err != nil {
		t.Fatal(err)
	}
}

func TestWriteRequiresCurrentReadBeforeOverwrite(t *testing.T) {
	workspace, reader := newReader(t)
	writer := newWriter(t, workspace)
	const name = "a.txt"
	path := filepath.Join(workspace.Root(), name)
	writeFile(t, workspace, name, "original")
	got := write(t, writer, name, "blind")
	if !got.IsError || !strings.Contains(got.Output, "call read first") {
		t.Fatalf("unread overwrite: %+v", got)
	}
	requireContent(t, path, "original")
	if got := read(t, reader, `{"path":"a.txt"}`); got.IsError {
		t.Fatal(got.Output)
	}
	got = write(t, writer, name, "new")
	if got.IsError || got.Output != "updated a.txt (1 lines, 3 bytes)" {
		t.Fatalf("first overwrite: %+v", got)
	}
	requireContent(t, path, "new")
	got = write(t, writer, path, "next\nline")
	if got.IsError || got.Output != "updated a.txt (2 lines, 9 bytes)" {
		t.Fatalf("consecutive overwrite: %+v", got)
	}
	requireContent(t, path, "next\nline")
	writeFile(t, workspace, name, "changed externally")
	got = write(t, writer, name, "stale")
	if !got.IsError || !strings.Contains(got.Output, "call read again") {
		t.Fatalf("stale overwrite: %+v", got)
	}
	requireContent(t, path, "changed externally")
}

func TestWriteEmptyContentMustBeExplicit(t *testing.T) {
	workspace, reader := newReader(t)
	writer := newWriter(t, workspace)
	writeFile(t, workspace, "old", "keep")
	if got := read(t, reader, `{"path":"old"}`); got.IsError {
		t.Fatal(got.Output)
	}
	for _, name := range []string{
		"old",
		"empty",
	} {
		for _, field := range []string{
			"",
			`,"content":null`,
		} {
			args := json.RawMessage(`{"path":"` + name + `"` + field + `}`)
			got, err := writer.Execute(t.Context(), args)
			if err != nil || !got.IsError || !strings.Contains(got.Output, "content is required") {
				t.Fatalf("implicit empty content for %s: %+v, %v", args, got, err)
			}
			requireContent(t, filepath.Join(workspace.Root(), "old"), "keep")
			requireMissing(t, filepath.Join(workspace.Root(), "empty"))
		}
	}
	for _, row := range []struct {
		name    string
		summary string
	}{
		{
			"empty",
			"created empty (0 lines, 0 bytes)",
		},
		{
			"old",
			"updated old (0 lines, 0 bytes)",
		},
	} {
		got := write(t, writer, row.name, "")
		if got.IsError || got.Output != row.summary {
			t.Fatalf("explicit empty content: %+v", got)
		}
		requireContent(t, filepath.Join(workspace.Root(), row.name), "")
		if err := workspace.CheckEditable(row.name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWriteSizeLimitInBytes(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	content := strings.Repeat("é", 1<<20)
	got := write(t, writer, "fits", content)
	if got.IsError || got.Output != "created fits (1 lines, 2097152 bytes)" {
		t.Fatalf("exact byte limit: %+v", got)
	}
	requireContent(t, filepath.Join(workspace.Root(), "fits"), content)
	for _, name := range []string{
		"new",
		"fits",
	} {
		got := write(t, writer, name, content+"x")
		if !got.IsError || !strings.Contains(got.Output, "2097152") || !strings.Contains(got.Output, "edit") {
			t.Fatalf("oversized write to %q: %+v", name, got)
		}
	}
	requireMissing(t, filepath.Join(workspace.Root(), "new"))
	requireContent(t, filepath.Join(workspace.Root(), "fits"), content)
}

func TestWriteRejectsDirectoryPaths(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	if err := os.Mkdir(filepath.Join(workspace.Root(), "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		".",
		"dir",
		"newdir/",
		"newdir" + string(filepath.Separator),
	} {
		got := write(t, writer, path, "text")
		if !got.IsError || !strings.Contains(got.Output, "directory") {
			t.Errorf("directory path %q: %+v", path, got)
		}
	}
	requireMissing(t, filepath.Join(workspace.Root(), "newdir"))
}

func TestWriteRejectsInvalidPath(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	for _, row := range []struct {
		path    string
		message string
	}{
		{
			"",
			"invalid workspace path",
		},
		{
			"../escape.txt",
			"outside workspace",
		},
	} {
		got := write(t, writer, row.path, "text")
		if !got.IsError || !strings.Contains(got.Output, row.message) {
			t.Errorf("invalid path %q: %+v", row.path, got)
		}
	}
	requireMissing(t, filepath.Join(workspace.Root(), "..", "escape.txt"))
}

func TestWriteRejectsOutsideSymlink(t *testing.T) {
	workspace := newWorkspace(t)
	target := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.Symlink(target, filepath.Join(workspace.Root(), "link")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	got := write(t, newWriter(t, workspace), "link", "text")
	if !got.IsError || !strings.Contains(got.Output, "outside workspace") {
		t.Fatalf("outside symlink: %+v", got)
	}
	requireMissing(t, target)
}

func TestWriteRejectsNamedPipe(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires a POSIX named pipe")
	}
	workspace := newWorkspace(t)
	path := filepath.Join(workspace.Root(), "pipe")
	if err := exec.Command("mkfifo", path).Run(); err != nil {
		t.Fatal(err)
	}
	got := write(t, newWriter(t, workspace), "pipe", "text")
	if !got.IsError || !strings.Contains(got.Output, "not a regular file") {
		t.Fatalf("named pipe: %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("expected original named pipe: %v, %v", info, err)
	}
}

func TestWritePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX permission bits")
	}
	workspace, reader := newReader(t)
	writer := newWriter(t, workspace)
	path := filepath.Join(workspace.Root(), "script")
	for _, want := range []os.FileMode{
		0o644,
		0o755,
	} {
		if want == 0o755 {
			if err := os.Chmod(path, want); err != nil {
				t.Fatal(err)
			}
			if got := read(t, reader, `{"path":"script"}`); got.IsError {
				t.Fatal(got.Output)
			}
		}
		if got := write(t, writer, "script", "echo hello"); got.IsError {
			t.Fatal(got.Output)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("file permissions = %o, want %o", info.Mode().Perm(), want)
		}
	}
}

func TestWriteRequiresWorkspace(t *testing.T) {
	if writer, err := builtin.NewWriteTool(nil); err == nil || writer != nil {
		t.Fatalf("expected constructor error, got %v, %v", writer, err)
	}
}

func TestWriteCanceled(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := writer.Execute(ctx, json.RawMessage(`{"path":"nested/file","content":"hello"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Fatalf("canceled write: %+v, %v", got, err)
	}
	requireMissing(t, filepath.Join(workspace.Root(), "nested"))
}

func TestWriteCanceledAfterStart(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got, err := writer.Execute(cancelAfterStart{
		Context: ctx,
		cancel:  cancel,
	}, json.RawMessage(`{"path":"nested/file","content":"hello"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Fatalf("interrupted write: %+v, %v", got, err)
	}
	requireMissing(t, filepath.Join(workspace.Root(), "nested"))
}

func TestWriteToolDefinition(t *testing.T) {
	workspace := newWorkspace(t)
	pool := tools.NewPool()
	if err := pool.Register(newWriter(t, workspace)); err != nil {
		t.Fatal(err)
	}
	definition := pool.Definitions()[0]
	if definition.Name != "write" {
		t.Fatalf("registered name = %q", definition.Name)
	}
	for _, word := range []string{
		"workspace",
		"parent directories",
		"overwrite",
		"read",
		"edit",
		"2 mib",
	} {
		if !strings.Contains(strings.ToLower(definition.Description), word) {
			t.Fatalf("missing %q in write description", word)
		}
	}
	var schema struct {
		Type                 string
		Required             []string
		AdditionalProperties *bool
		Properties           map[string]struct {
			Type        string
			Description string
		}
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties ||
		!slices.Equal(schema.Required, []string{
			"path",
			"content",
		}) || len(schema.Properties) != 2 {
		t.Fatalf("unexpected write schema: %s", definition.Parameters)
	}
	for _, name := range schema.Required {
		if field := schema.Properties[name]; field.Type != "string" || field.Description == "" {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
	got, err := pool.Execute(t.Context(), "write", json.RawMessage(`{"path":"notes","content":"hello"}`))
	if err != nil || got.IsError || got.Output != "created notes (1 lines, 5 bytes)" {
		t.Fatalf("registered write: %+v, %v", got, err)
	}
	requireContent(t, filepath.Join(workspace.Root(), "notes"), "hello")
}

func TestWriteMalformedArguments(t *testing.T) {
	workspace := newWorkspace(t)
	writer := newWriter(t, workspace)
	got, err := writer.Execute(t.Context(), json.RawMessage("{bad"))
	if err != nil || !got.IsError || !strings.Contains(got.Output, "invalid tool arguments") {
		t.Fatalf("malformed arguments: %+v, %v", got, err)
	}
}

func TestWriteFailedReplacementKeepsOriginal(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows read-only file semantics")
	}
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", "original")
	path := filepath.Join(workspace.Root(), "notes")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Error(err)
		}
	})
	if got := read(t, reader, `{"path":"notes"}`); got.IsError {
		t.Fatal(got.Output)
	}
	got := write(t, newWriter(t, workspace), "notes", "replacement")
	if !got.IsError || !strings.Contains(got.Output, "write") {
		t.Fatalf("expected failed replacement: %+v", got)
	}
	requireContent(t, path, "original")
	entries, err := os.ReadDir(workspace.Root())
	if err != nil || len(entries) != 1 {
		t.Fatalf("failed replacement left unexpected files: %v, %v", entries, err)
	}
}
