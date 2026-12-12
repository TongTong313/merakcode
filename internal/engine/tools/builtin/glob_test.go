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
	"strings"
	"testing"
	"time"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

func newGlob(t *testing.T, files ...string) (*workspaces.Workspace, *builtin.GlobTool) {
	t.Helper()
	workspace := newWorkspace(t)
	for _, name := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(workspace.Root(), name)), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, workspace, name, "")
	}
	finder, err := builtin.NewGlobTool(workspace)
	if err != nil {
		t.Fatal(err)
	}
	return workspace, finder
}

func glob(t *testing.T, finder *builtin.GlobTool, pattern, path string) tools.Result {
	t.Helper()
	args, err := json.Marshal(map[string]string{"pattern": pattern, "path": path})
	if err != nil {
		t.Fatal(err)
	}
	got, err := finder.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// requireGlobPaths checks membership independently of modification times.
func requireGlobPaths(t *testing.T, got tools.Result, want ...string) {
	t.Helper()
	paths := strings.Split(got.Output, "\n")
	slices.Sort(paths)
	slices.Sort(want)
	if got.IsError || !slices.Equal(paths, want) {
		t.Fatalf("got %+v, want paths %q", got, want)
	}
}

func TestGlobSingleLevel(t *testing.T) {
	_, finder := newGlob(t, "main.go", "sub/app.go", "README.md", "dir.go/notes")
	requireGlobPaths(t, glob(t, finder, "*.go", ""), "main.go")
}

func TestGlobPatterns(t *testing.T) {
	_, finder := newGlob(t, "main.go", "a/b/app.go", "a/c.txt", "a/b/c.txt", "web/a.ts", "web/b.tsx", "web/c.js")
	for _, row := range []struct {
		pattern string
		want    []string
	}{
		{"**/*.go", []string{"a/b/app.go", "main.go"}},
		{"a/**/c.txt", []string{"a/b/c.txt", "a/c.txt"}},
		{"**/main.go", []string{"main.go"}},
		{"**/**/*.go", []string{"a/b/app.go", "main.go"}},
		{"**/*.{ts,tsx}", []string{"web/a.ts", "web/b.tsx"}},
		{"web/?.ts", []string{"web/a.ts"}},
		{"web/[ab].*", []string{"web/a.ts", "web/b.tsx"}},
	} {
		t.Run(row.pattern, func(t *testing.T) {
			requireGlobPaths(t, glob(t, finder, row.pattern, ""), row.want...)
		})
	}
}

func TestGlobTrailingDoubleStar(t *testing.T) {
	_, finder := newGlob(t, "a/x.txt", "a/b/c.txt", "other.txt")
	requireGlobPaths(t, glob(t, finder, "a/**", ""), "a/b/c.txt", "a/x.txt")
	requireGlobPaths(t, glob(t, finder, "**", ""), "a/b/c.txt", "a/x.txt", "other.txt")

	_, singleFile := newGlob(t, "a")
	if got := glob(t, singleFile, "a/**", ""); got.IsError || got.Output != "(no files matched)" {
		t.Fatalf("a file cannot be its own descendant: %+v", got)
	}
}

func TestGlobNormalizesPattern(t *testing.T) {
	_, finder := newGlob(t, "main.go", "sub/app.go")
	for _, row := range []struct{ pattern, want string }{
		{"./*.go", "main.go"},
		{`sub\*.go`, "sub/app.go"},
		{"  ./sub//./*.go  ", "sub/app.go"},
	} {
		if got := glob(t, finder, row.pattern, ""); got.IsError || got.Output != row.want {
			t.Errorf("pattern %q: %+v, want %q", row.pattern, got, row.want)
		}
	}
}

func TestGlobNoMatches(t *testing.T) {
	_, finder := newGlob(t, "main.go")
	if got := glob(t, finder, "**/*.py", ""); got.IsError || got.Output != "(no files matched)" {
		t.Fatalf("no matches: %+v", got)
	}
}

func TestGlobRejectsInvalidPatterns(t *testing.T) {
	_, finder := newGlob(t)
	for _, pattern := range []string{
		"", "   ", ".", "./.", "/", "sub/", `sub\`, "../**/*.go", `a\..\file`, "[unclosed", "{unclosed",
	} {
		if got := glob(t, finder, pattern, ""); !got.IsError || !strings.Contains(got.Output, "pattern") {
			t.Errorf("invalid pattern %q: %+v", pattern, got)
		}
	}
}

func TestGlobSearchDirectory(t *testing.T) {
	workspace, finder := newGlob(t, "main.go", "sub/app.go", "sub/deeper/other.go")
	for _, row := range []struct{ path, want string }{
		{"sub", "sub/app.go"},
		{filepath.Join(workspace.Root(), "sub"), "sub/app.go"},
		{"   ", "main.go"},
	} {
		if got := glob(t, finder, "*.go", row.path); got.IsError || got.Output != row.want {
			t.Errorf("path %q: %+v, want %q", row.path, got, row.want)
		}
	}
}

func TestGlobRejectsInvalidSearchDirectory(t *testing.T) {
	_, finder := newGlob(t, "main.go")
	for _, row := range []struct{ path, problem string }{
		{"missing", `directory "missing" does not exist`},
		{"main.go", `path "main.go" is not a directory`},
		{"../escape", "outside workspace"},
	} {
		if got := glob(t, finder, "*", row.path); !got.IsError || !strings.Contains(got.Output, row.problem) {
			t.Errorf("path %q: %+v, want %q", row.path, got, row.problem)
		}
	}
}

func TestGlobSkipsNoiseDirectories(t *testing.T) {
	_, finder := newGlob(t, ".git/config.go", "node_modules/pkg/a.go", ".github/ci.go", "app.go", "sub/.git/nested.go")
	requireGlobPaths(t, glob(t, finder, "**/*.go", ""), ".github/ci.go", "app.go")
}

func TestGlobExplicitNoiseDirectory(t *testing.T) {
	_, finder := newGlob(t, ".git/config.go", "node_modules/pkg/a.go", "node_modules/pkg/.git/nested.go")
	requireGlobPaths(t, glob(t, finder, "**/*.go", ".git"), ".git/config.go")
	requireGlobPaths(t, glob(t, finder, "**/*.go", "node_modules"), "node_modules/pkg/a.go")
}

func TestGlobSymlinks(t *testing.T) {
	workspace, finder := newGlob(t, "src/app.go")
	outside := filepath.Join(t.TempDir(), "external.go")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"alias.go":    filepath.Join(workspace.Root(), "src", "app.go"),
		"escape.go":   outside,
		"dangling.go": "missing.go",
		"folder.go":   filepath.Join(workspace.Root(), "src"),
	} {
		if err := os.Symlink(target, filepath.Join(workspace.Root(), name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	requireGlobPaths(t, glob(t, finder, "**/*.go", ""), "alias.go", "src/app.go")
}

func TestGlobSkipsNamedPipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX named pipe")
	}
	workspace, finder := newGlob(t, "main.go")
	if err := exec.Command("mkfifo", filepath.Join(workspace.Root(), "pipe.go")).Run(); err != nil {
		t.Fatal(err)
	}
	requireGlobPaths(t, glob(t, finder, "*.go", ""), "main.go")
}

func TestGlobUnreadableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX directory permissions")
	}
	workspace, finder := newGlob(t, "locked/hidden.go", "visible.go")
	locked := filepath.Join(workspace.Root(), "locked")
	if err := os.Chmod(locked, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o700); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("current user can still read the directory")
	}
	if got := glob(t, finder, "**", "locked"); !got.IsError || !strings.Contains(got.Output, "locked") {
		t.Fatalf("unreadable search root: %+v", got)
	}
	requireGlobPaths(t, glob(t, finder, "**", ""), "visible.go")
}

func TestGlobSortsByRecencyThenPath(t *testing.T) {
	workspace, finder := newGlob(t, "a/child.go", "a.go", "z.go")
	older := time.Unix(1700000000, 0)
	for name, modified := range map[string]time.Time{
		"a/child.go": older,
		"a.go":       older,
		"z.go":       older.Add(time.Hour),
	} {
		if err := os.Chtimes(filepath.Join(workspace.Root(), name), modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	// Directory traversal visits a/child.go before a.go, the reverse of path order.
	if got := glob(t, finder, "**/*.go", ""); got.IsError || got.Output != "z.go\na.go\na/child.go" {
		t.Fatalf("wrong file order: %+v", got)
	}
}

func TestGlobResultLimit(t *testing.T) {
	workspace, finder := newGlob(t)
	for i := range 205 {
		name := fmt.Sprintf("%03d.go", i)
		writeFile(t, workspace, name, "")
		modified := time.Unix(1700000000+int64(i)*60, 0)
		if err := os.Chtimes(filepath.Join(workspace.Root(), name), modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	got := glob(t, finder, "*.go", "")
	lines := strings.Split(got.Output, "\n")
	if got.IsError || len(lines) != 201 || lines[0] != "204.go" || lines[199] != "005.go" ||
		lines[200] != "[Showing 200 of 205 matches; narrow pattern or path to see more.]" {
		t.Fatalf("got %d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}

func TestGlobByteLimit(t *testing.T) {
	// Each path is 338 UTF-8 bytes but short enough for Windows even with the temp directory.
	directory := strings.Repeat("界", 55)
	prefix := directory + "/" + directory + "/"
	files := make([]string, 160)
	for i := range files {
		files[i] = fmt.Sprintf("%s%03d.go", prefix, i)
	}
	_, finder := newGlob(t, files...)
	got := glob(t, finder, "**/*.go", "")
	body, notice, found := strings.Cut(got.Output, "\n[")
	// 151 paths and 150 newlines fit in 50 KiB. The next path must be omitted in full.
	if got.IsError || !found || len(body) != 51188 || strings.Count(body, "\n") != 150 ||
		notice != "Showing 151 of 160 matches; narrow pattern or path to see more.]" {
		t.Fatalf("got %d body bytes, notice %q", len(body), notice)
	}
}

func TestGlobRequiresWorkspace(t *testing.T) {
	if finder, err := builtin.NewGlobTool(nil); err == nil || finder != nil {
		t.Fatalf("NewGlobTool(nil) = %v, %v", finder, err)
	}
}

func TestGlobToolDefinition(t *testing.T) {
	_, finder := newGlob(t, "main.go")
	pool := tools.NewPool()
	if err := pool.Register(finder); err != nil {
		t.Fatal(err)
	}
	definition := pool.Definitions()[0]
	if definition.Name != "glob" {
		t.Fatalf("registered name = %q", definition.Name)
	}
	for _, term := range []string{"**", "?", "[...]", "{a,b}", ".git", "node_modules", "200", "workspace-relative", "most recently modified"} {
		if !strings.Contains(definition.Description, term) {
			t.Errorf("missing %q in glob description", term)
		}
	}
	var schema struct {
		Type                 string
		Required             []string
		AdditionalProperties *bool
		Properties           map[string]struct{ Type, Description string }
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || !slices.Equal(schema.Required, []string{"pattern"}) ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 2 {
		t.Fatalf("unexpected glob schema: %s", definition.Parameters)
	}
	for _, name := range []string{"pattern", "path"} {
		if field := schema.Properties[name]; field.Type != "string" || field.Description == "" {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
	got, err := pool.Execute(t.Context(), "glob", json.RawMessage(`{"pattern":"*.go"}`))
	if err != nil || got.IsError || got.Output != "main.go" {
		t.Fatalf("registered glob: %+v, %v", got, err)
	}
}

func TestGlobMalformedArguments(t *testing.T) {
	_, finder := newGlob(t)
	got, err := finder.Execute(t.Context(), json.RawMessage(`{bad`))
	if err != nil || !got.IsError || !strings.Contains(got.Output, "invalid tool arguments") {
		t.Fatalf("malformed arguments: %+v, %v", got, err)
	}
}

func TestGlobCanceled(t *testing.T) {
	_, finder := newGlob(t, "main.go")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, args := range []string{`{"pattern":"*.go"}`, `{bad`} {
		got, err := finder.Execute(ctx, json.RawMessage(args))
		if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
			t.Fatalf("canceled search: %+v, %v", got, err)
		}
	}
}

func TestGlobCanceledDuringWalk(t *testing.T) {
	_, finder := newGlob(t, "first.go", "second.go")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel during traversal so the caller must not receive a partial list.
	interrupted := &triggerAfterChecks{Context: ctx, remaining: 3, onTrigger: cancel}
	got, err := finder.Execute(interrupted, json.RawMessage(`{"pattern":"*.go"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Fatalf("interrupted search: %+v, %v", got, err)
	}
}
