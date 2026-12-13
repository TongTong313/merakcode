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
	"time"
	"unicode/utf8"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

func newGrep(t *testing.T) (*workspaces.Workspace, *builtin.GrepTool) {
	t.Helper()
	return newGrepWithRipgrep(t, "")
}

func newGrepWithRipgrep(t *testing.T, ripgrepPath string) (*workspaces.Workspace, *builtin.GrepTool) {
	t.Helper()
	workspace := newWorkspace(t)
	search, err := builtin.NewGrepTool(workspace, ripgrepPath)
	if err != nil {
		t.Fatal(err)
	}
	return workspace, search
}

func writeGrepFiles(t *testing.T, workspace *workspaces.Workspace, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(workspace.Root(), name)), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, workspace, name, "hit\n")
	}
}

func grep(t *testing.T, search *builtin.GrepTool, args string) tools.Result {
	t.Helper()
	got, err := search.Execute(t.Context(), json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func requireGrepOutput(t *testing.T, search *builtin.GrepTool, args, want string) {
	t.Helper()
	if got := grep(t, search, args); got != tools.TextResult(want) {
		t.Fatalf("grep %s: got %+v, want %q", args, got, want)
	}
}

func TestGrepThroughPool(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "main.go", "package main\n\nfunc Hello() {}\n")
	pool := tools.NewPool()
	if err := pool.Register(search); err != nil {
		t.Fatal(err)
	}

	args := json.RawMessage(`{"pattern":"func\\s+Hello","path":"main.go"}`)
	got, err := pool.Execute(t.Context(), "grep", args)
	if err != nil || got != tools.TextResult("main.go:3:func Hello() {}") {
		t.Fatalf("grep through pool: %+v, %v", got, err)
	}
}

func TestGrepNoMatches(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "main.go", "package main\n")
	requireGrepOutput(t, search, `{"pattern":"missing","path":"main.go"}`, "(no matches found)")
}

func TestGrepLineEndings(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "lines", "hello\r\nhello\n\r\nhello\r")
	requireGrepOutput(t, search, `{"pattern":"hello$","path":"lines"}`, "lines:1:hello\nlines:2:hello")
	requireGrepOutput(t, search, `{"pattern":"^$","path":"lines"}`, "lines:3:")
	requireGrepOutput(t, search, `{"pattern":"hello\\r$","path":"lines"}`, "lines:4:hello\r")
}

func TestGrepWalkOrder(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "a.go", "a/sub/deep.go")
	writeFile(t, workspace, "a/child.go", "hit one\nmiss\nhit two")
	requireGrepOutput(t, search, `{"pattern":"hit"}`,
		"a/child.go:1:hit one\na/child.go:3:hit two\na/sub/deep.go:1:hit\na.go:1:hit")
}

func TestGrepUnreadableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX directory permissions")
	}
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "locked/hidden.go", "visible.go")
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

	requireGrepOutput(t, search, `{"pattern":"hit"}`, "visible.go:1:hit")
	if got := grep(t, search, `{"pattern":"hit","path":"locked"}`); !got.IsError {
		t.Fatalf("unreadable search root: %+v", got)
	}
}

func TestGrepDirectoryScope(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "sub/deep/a.go", "other.go")
	for _, directory := range []string{"sub", filepath.Join(workspace.Root(), "sub")} {
		args, err := json.Marshal(map[string]string{
			"pattern": "hit",
			"path":    directory,
		})
		if err != nil {
			t.Fatal(err)
		}
		requireGrepOutput(t, search, string(args), "sub/deep/a.go:1:hit")
	}
	requireGrepOutput(t, search, `{"pattern":"hit","path":"   "}`, "other.go:1:hit\nsub/deep/a.go:1:hit")
}

func TestGrepSingleFileScope(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "pkg/a.go", "pkg/b.go", "a.go")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"pkg/a.go"}`, "pkg/a.go:1:hit")
}

func TestGrepGlobBasenames(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "app.go", "lib/a.ts", "lib/sub/b.go", "lib/doc.md")
	requireGrepOutput(t, search, `{"pattern":"hit","glob":"*.go"}`,
		"app.go:1:hit\nlib/sub/b.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","glob":"*.{go,ts}"}`,
		"app.go:1:hit\nlib/a.ts:1:hit\nlib/sub/b.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"lib/doc.md","glob":"*.go"}`,
		"(no matches found)")
}

func TestGrepGlobPaths(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "app.go", "pkg/a.go", "pkg/sub/b.go", "sub/c.go")
	requireGrepOutput(t, search, `{"pattern":"hit","glob":"pkg/**/*.go"}`,
		"pkg/a.go:1:hit\npkg/sub/b.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","glob":"./*.go"}`, "app.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","glob":"sub\\*.go"}`, "sub/c.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"pkg","glob":"sub/*.go"}`, "pkg/sub/b.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"pkg/a.go","glob":"pkg/*.go"}`, "pkg/a.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"pkg/a.go","glob":"./*.go"}`, "(no matches found)")
}

func TestGrepCaseInsensitive(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "notes", "Hello\nworld\nWORLD\nother")
	requireGrepOutput(t, search, `{"pattern":"hello|world"}`, "notes:2:world")
	requireGrepOutput(t, search, `{"pattern":"hello|world","case_insensitive":true}`,
		"notes:1:Hello\nnotes:2:world\nnotes:3:WORLD")
}

func TestGrepSkipsNoiseDirectories(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, ".git/config", "node_modules/a", "src/.git/refs", ".github/ci", "app")
	requireGrepOutput(t, search, `{"pattern":"hit"}`, ".github/ci:1:hit\napp:1:hit")
}

func TestGrepExplicitNoiseDirectory(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, ".git/config", "node_modules/a", "node_modules/.git/refs")
	requireGrepOutput(t, search, `{"pattern":"hit","path":".git"}`, ".git/config:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"node_modules"}`, "node_modules/a:1:hit")
}

func TestGrepBinarySample(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "binary", "hit\n"+strings.Repeat("x", 507)+"\x00")
	writeFile(t, workspace, "text", "hit\n"+strings.Repeat("x", 508)+"\x00")
	requireGrepOutput(t, search, `{"pattern":"hit"}`, "text:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"binary"}`, "(no matches found)")
}

func TestGrepFileSizeLimit(t *testing.T) {
	workspace, search := newGrep(t)
	// Fill 1024 blocks of 4096 bytes, reserving the last four bytes for the match.
	block := strings.Repeat("x", 4095) + "\n"
	atLimit := strings.Repeat(block, 1023) + strings.Repeat("x", 4091) + "\nhit\n"
	writeFile(t, workspace, "large", atLimit+"x")
	writeFile(t, workspace, "exact", atLimit)
	requireGrepOutput(t, search, `{"pattern":"hit"}`, "exact:1025:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"large"}`, "(no matches found)")
}

func TestGrepSymlinks(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "pkg/real.txt")
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("hit"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"alias.go":    filepath.Join(workspace.Root(), "pkg", "real.txt"),
		"pkg/link.go": "real.txt",
		"escape.go":   outside,
		"dangling.go": "missing.go",
		"folder.go":   filepath.Join(workspace.Root(), "pkg"),
	} {
		if err := os.Symlink(target, filepath.Join(workspace.Root(), name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}

	requireGrepOutput(t, search, `{"pattern":"hit","glob":"*.go"}`, "alias.go:1:hit\npkg/link.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"alias.go"}`, "alias.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"alias.go","glob":"*.go"}`, "alias.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"alias.go","glob":"*.txt"}`, "(no matches found)")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"folder.go/link.go","glob":"pkg/*.go"}`, "pkg/link.go:1:hit")
	if got := grep(t, search, `{"pattern":"hit","path":"escape.go"}`); !got.IsError {
		t.Fatalf("outside link: %+v", got)
	}
}

func TestGrepUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX file permissions")
	}
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "locked", "visible")
	locked := filepath.Join(workspace.Root(), "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("current user can still read the file")
	}
	requireGrepOutput(t, search, `{"pattern":"hit"}`, "visible:1:hit")
	if got := grep(t, search, `{"pattern":"hit","path":"locked"}`); !got.IsError {
		t.Fatalf("unreadable file: %+v", got)
	}
}

func TestGrepNamedPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX named pipe")
	}
	workspace, search := newGrep(t)
	writeFile(t, workspace, "visible", "hit")
	if err := exec.Command("mkfifo", filepath.Join(workspace.Root(), "pipe")).Run(); err != nil {
		t.Fatal(err)
	}
	// With no writer, opening the pipe for reading would block.
	requireGrepOutput(t, search, `{"pattern":"hit"}`, "visible:1:hit")
	if got := grep(t, search, `{"pattern":"hit","path":"pipe"}`); !got.IsError || !strings.Contains(got.Output, "regular file") {
		t.Fatalf("named pipe: %+v", got)
	}
}

func TestGrepLongLine(t *testing.T) {
	workspace, search := newGrep(t)
	prefix := strings.Repeat("界", 25*1024)
	line := prefix + "needle" + strings.Repeat("z", 5*1024-len("needle"))
	writeFile(t, workspace, "bundle.js", line+"\r\nneedle\n"+line)
	got := grep(t, search, `{"pattern":"needle","path":"bundle.js"}`)
	snippet := strings.Repeat("界", 300) + "..."
	want := "bundle.js:1:" + snippet + "\nbundle.js:2:needle\nbundle.js:3:" + snippet
	if got != tools.TextResult(want) || !utf8.ValidString(got.Output) {
		t.Fatalf("long line: got %d bytes, IsError=%t, valid UTF-8=%t",
			len(got.Output), got.IsError, utf8.ValidString(got.Output))
	}
}

const grepLimitNotice = "\n[Truncated at output limit; narrow pattern, path, or glob filter.]"

func TestGrepMatchLimit(t *testing.T) {
	workspace, search := newGrep(t)
	hits := strings.Repeat("hit\n", 100)
	writeFile(t, workspace, "a", hits+"miss\n")
	got := grep(t, search, `{"pattern":"hit"}`)
	lines := strings.Split(got.Output, "\n")
	if got.IsError || len(lines) != 100 || lines[0] != "a:1:hit" || lines[99] != "a:100:hit" {
		t.Fatalf("at limit: %d lines, last %q", len(lines), lines[len(lines)-1])
	}

	writeFile(t, workspace, "b", strings.Repeat("hit\n", 5))
	requireGrepOutput(t, search, `{"pattern":"hit"}`, got.Output+grepLimitNotice)
	writeFile(t, workspace, "a", hits+strings.Repeat("hit\n", 5))
	requireGrepOutput(t, search, `{"pattern":"hit","path":"a"}`, got.Output+grepLimitNotice)
}

func TestGrepByteLimit(t *testing.T) {
	workspace, search := newGrep(t)
	const args = `{"pattern":"界"}`
	line := strings.Repeat("界", 300)
	// With "a:N:" and newlines, the first 56 lines take 50,727 bytes.
	// "a:57:" plus 156 three-byte characters fills the remaining 473 bytes.
	first := strings.Repeat(line+"\n", 56)
	exact := first + strings.Repeat("界", 156)
	writeFile(t, workspace, "a", exact)
	atLimit := grep(t, search, args)
	if atLimit.IsError || len(atLimit.Output) != 50*1024 || strings.Contains(atLimit.Output, grepLimitNotice) {
		t.Fatalf("at limit: %d bytes, IsError=%t", len(atLimit.Output), atLimit.IsError)
	}

	writeFile(t, workspace, "a", strings.Repeat(line+"\n", 60))
	got := grep(t, search, args)
	body, truncated := strings.CutSuffix(got.Output, grepLimitNotice)
	if got.IsError || !truncated || len(body) != 50726 || !strings.HasSuffix(body, "a:56:"+line) {
		t.Fatalf("over limit: %d body bytes, truncated=%t, IsError=%t", len(body), truncated, got.IsError)
	}
	writeFile(t, workspace, "a", exact+"x")
	if extra := grep(t, search, args); extra != got {
		t.Fatalf("one byte over: %d output bytes, IsError=%t", len(extra.Output), extra.IsError)
	}
}

func TestGrepInvalidArguments(t *testing.T) {
	_, search := newGrep(t)
	for _, row := range []struct {
		args    string
		message string
	}{
		{
			args:    `{}`,
			message: "pattern must not be empty",
		},
		{
			args:    `{"pattern":"   "}`,
			message: "pattern must not be empty",
		},
		{
			args:    `{"pattern":"(unclosed"}`,
			message: "invalid regex pattern",
		},
		{
			args:    `{"pattern":"hit","glob":"[bad"}`,
			message: "invalid glob pattern",
		},
		{
			args:    `{"pattern":"hit","glob":"sub/"}`,
			message: "invalid glob pattern",
		},
		{
			args:    `{"pattern":"hit","glob":"../a"}`,
			message: "invalid glob pattern",
		},
		{
			args:    `{"pattern":"hit","path":"missing"}`,
			message: "does not exist",
		},
		{
			args:    `{"pattern":"hit","path":"../escape"}`,
			message: "outside workspace",
		},
		{
			args:    `{"pattern":`,
			message: "invalid tool arguments",
		},
	} {
		if got := grep(t, search, row.args); !got.IsError || !strings.Contains(got.Output, row.message) {
			t.Errorf("grep %s: got %+v, want error containing %q", row.args, got, row.message)
		}
	}
}

func TestGrepRequiresWorkspace(t *testing.T) {
	if search, err := builtin.NewGrepTool(nil, ""); err == nil || search != nil {
		t.Fatalf("nil workspace: %v, %v", search, err)
	}
}

func TestGrepToolDefinition(t *testing.T) {
	_, search := newGrep(t)
	definition := search.Definition()
	if definition.Name != "grep" {
		t.Fatalf("name = %q", definition.Name)
	}
	for _, term := range []string{
		"RE2", "file", "directory", "glob", "case_insensitive", "ripgrep", ".gitignore", ".git", "node_modules",
		"binary", "4 MiB", "100", "50 KiB", "300", "relpath:line:text",
	} {
		if !strings.Contains(definition.Description, term) {
			t.Errorf("missing %q in grep description", term)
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
	if schema.Type != "object" || !slices.Equal(schema.Required, []string{"pattern"}) ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 4 {
		t.Fatalf("unexpected grep schema: %s", definition.Parameters)
	}
	for name, want := range map[string]string{
		"pattern":          "string",
		"path":             "string",
		"glob":             "string",
		"case_insensitive": "boolean",
	} {
		if field := schema.Properties[name]; field.Type != want || field.Description == "" {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
}

func requireGrepCanceled(t *testing.T, search *builtin.GrepTool, ctx context.Context, args string) {
	t.Helper()
	got, err := search.Execute(ctx, json.RawMessage(args))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Fatalf("interrupted grep: %d bytes, IsError=%t, error=%v", len(got.Output), got.IsError, err)
	}
}

func TestGrepCanceled(t *testing.T) {
	_, search := newGrep(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	requireGrepCanceled(t, search, ctx, `{"pattern":"("}`)
}

func TestGrepCanceledDuringWalk(t *testing.T) {
	workspace, search := newGrep(t)
	writeGrepFiles(t, workspace, "a", "b", "c")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel between files so even matches collected from the first file are discarded.
	interrupted := &triggerAfterChecks{
		Context:   ctx,
		remaining: 7,
		onTrigger: cancel,
	}
	requireGrepCanceled(t, search, interrupted, `{"pattern":"hit"}`)
}

func TestGrepCanceledDuringFileScan(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "empty", "")
	writeFile(t, workspace, "binary", "hit\x00")
	for _, name := range []string{"empty", "binary"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// Neither file produces a match at which to observe cancellation.
			interrupted := &triggerAfterChecks{
				Context:   ctx,
				remaining: 2,
				onTrigger: cancel,
			}
			requireGrepCanceled(t, search, interrupted, `{"pattern":"hit","path":"`+name+`"}`)
		})
	}
}

func TestGrepCanceledDuringLongLine(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "bundle", "hit\n"+strings.Repeat("x", 80*1024)+"hit")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Interrupt the long second line after the first match was collected.
	interrupted := &triggerAfterChecks{
		Context:   ctx,
		remaining: 8,
		onTrigger: cancel,
	}
	requireGrepCanceled(t, search, interrupted, `{"pattern":"hit","path":"bundle"}`)
}

func TestGrepCanceledAfterStart(t *testing.T) {
	workspace, search := newGrep(t)
	writeFile(t, workspace, "file", "hit")
	for _, name := range []string{"file", "missing"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			interrupted := cancelAfterStart{
				Context: ctx,
				cancel:  cancel,
			}
			requireGrepCanceled(t, search, interrupted, `{"pattern":"hit","path":"`+name+`"}`)
		})
	}
}

func TestGrepRipgrepStartFailureFallsBack(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-rg")
	workspace, search := newGrepWithRipgrep(t, missing)
	writeGrepFiles(t, workspace, "main.go", "sub/app.go")
	requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit\nsub/app.go:1:hit")
}

func TestGrepRipgrep(t *testing.T) {
	ripgrepPath := buildFakeRipgrep(t)

	t.Run("UsesOnlyListedFiles", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "main.go", "other.go")
		writeFile(t, workspace, "rg-files", "main.go\x00")
		requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit")
	})

	t.Run("FiltersListedFiles", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "README.md", "main.go", "pkg/sub/a.go", "!notes.go", "other.go")
		candidates := "README.md\x00./main.go\x00" + filepath.FromSlash("pkg/sub/a.go") + "\x00!notes.go\x00"
		writeFile(t, workspace, "rg-files", candidates)

		requireGrepOutput(t, search, `{"pattern":"hit","glob":"*.go"}`,
			"main.go:1:hit\npkg/sub/a.go:1:hit\n!notes.go:1:hit")
		requireGrepOutput(t, search, `{"pattern":"hit","glob":"./*.go"}`, "main.go:1:hit\n!notes.go:1:hit")
		requireGrepOutput(t, search, `{"pattern":"hit","glob":"pkg/**/*.go"}`, "pkg/sub/a.go:1:hit")
		requireGrepOutput(t, search, `{"pattern":"hit","glob":"!notes.go"}`, "!notes.go:1:hit")
		requireGrepOutput(t, search, `{"pattern":"hit","glob":"other.go"}`, "(no matches found)")
	})

	t.Run("SearchDirectory", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "sub/app.go", "sub/other.go")
		// Only a process started in sub can read this list.
		writeFile(t, workspace, "sub/rg-files", "app.go\x00")
		requireGrepOutput(t, search, `{"pattern":"hit","path":"sub"}`, "sub/app.go:1:hit")
	})

	t.Run("ExplicitFileBypassesIgnoreRules", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "main.go")
		writeFile(t, workspace, "rg-files", "")
		writeFile(t, workspace, "rg-status", "1")

		requireGrepOutput(t, search, `{"pattern":"hit"}`, "(no matches found)")
		requireGrepOutput(t, search, `{"pattern":"hit","path":"main.go"}`, "main.go:1:hit")
	})

	t.Run("RejectsUnsafeCandidates", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "escape.go", "sub/main.go", "sub/absolute.go", "sub/dir.go/child.go")
		writeFile(t, workspace, "sub/large.go", "hit\n"+strings.Repeat("x", 4<<20))
		candidates := strings.Join([]string{
			"../escape.go",
			filepath.Join(workspace.Root(), "sub", "absolute.go"),
			"dir.go",
			"large.go",
			"missing.go",
			"main.go",
		}, "\x00") + "\x00"
		writeFile(t, workspace, "sub/rg-files", candidates)
		requireGrepOutput(t, search, `{"pattern":"hit","path":"sub"}`, "sub/main.go:1:hit")
	})

	t.Run("RejectsEscapingSymlinks", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "main.go", "other.go")
		outside := t.TempDir()
		secret := filepath.Join(outside, "secret.go")
		if err := os.WriteFile(secret, []byte("hit"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, target := range map[string]string{
			"link.go": secret,
			"linkdir": outside,
		} {
			if err := os.Symlink(target, filepath.Join(workspace.Root(), name)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlinks unavailable: %v", err)
				}
				t.Fatal(err)
			}
		}
		writeFile(t, workspace, "rg-files", "link.go\x00linkdir/secret.go\x00main.go\x00")
		requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit")
	})

	t.Run("RequiresAbsolutePath", func(t *testing.T) {
		for _, executable := range []string{"", "  ", "rg"} {
			workspace, search := newGrepWithRipgrep(t, executable)
			writeGrepFiles(t, workspace, "main.go", "ignored.go")
			writeFile(t, workspace, ".ignore", "ignored.go\n")
			requireGrepOutput(t, search, `{"pattern":"hit"}`, "ignored.go:1:hit\nmain.go:1:hit")
		}

		workspace, search := newGrepWithRipgrep(t, "  "+ripgrepPath+"  ")
		writeGrepFiles(t, workspace, "main.go", "ignored.go")
		writeFile(t, workspace, "rg-files", "main.go\x00")
		requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit")
	})

	t.Run("EmptyListDoesNotRescan", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "sub/ignored.go")
		writeFile(t, workspace, "sub/rg-files", "")
		for _, code := range []string{"0", "1"} {
			writeFile(t, workspace, "sub/rg-status", code)
			requireGrepOutput(t, search, `{"pattern":"hit","path":"sub","glob":"*.go"}`, "(no matches found)")
		}
	})

	t.Run("DiscardsMatchesOnFailure", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "main.go", "other.go")
		writeFile(t, workspace, "rg-files", "main.go\x00")
		for _, code := range []string{"2", "7"} {
			writeFile(t, workspace, "rg-status", code)
			requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit\nother.go:1:hit")
		}
	})

	t.Run("DiscardsMatchesOnTruncatedPath", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "main.go", "other.go")
		writeFile(t, workspace, "rg-files", "main.go\x00oth")
		requireGrepOutput(t, search, `{"pattern":"hit"}`, "main.go:1:hit\nother.go:1:hit")
	})

	t.Run("StopsStreamingAtLimit", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeGrepFiles(t, workspace, "a.go")
		writeFile(t, workspace, "main.go", strings.Repeat("hit\n", 101))
		writeFile(t, workspace, "rg-files", "main.go\x00")
		writeFile(t, workspace, "rg-status", "stream")

		// The child never exits on its own. Bound the wait if early stopping breaks.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		got, err := search.Execute(ctx, json.RawMessage(`{"pattern":"hit"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, truncated := strings.CutSuffix(got.Output, grepLimitNotice)
		lines := strings.Split(body, "\n")
		if got.IsError || !truncated || len(lines) != 100 || lines[0] != "main.go:1:hit" || lines[99] != "main.go:100:hit" {
			t.Fatalf("unexpected streaming result: %d lines, truncated=%t, first=%q", len(lines), truncated, lines[0])
		}
	})

	t.Run("CanceledDuringSearch", func(t *testing.T) {
		workspace, search := newGrepWithRipgrep(t, ripgrepPath)
		writeFile(t, workspace, "main.go", "miss\n")
		writeFile(t, workspace, "rg-files", "main.go\x00")
		writeFile(t, workspace, "rg-status", "stream")

		// Wait for the child to write a record before canceling the search.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		go func() {
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if _, err := os.Stat(filepath.Join(workspace.Root(), "started")); err == nil {
						cancel()
						return
					}
				}
			}
		}()
		requireGrepCanceled(t, search, ctx, `{"pattern":"hit"}`)
	})
}

func TestGrepRealRipgrep(t *testing.T) {
	ripgrepPath, err := exec.LookPath("rg")
	if err != nil {
		t.Skip("ripgrep is not installed")
	}
	workspace, search := newGrepWithRipgrep(t, ripgrepPath)
	writeGrepFiles(t, workspace,
		"main.go",
		"ignored.go",
		"dist/bundle.go",
		".github/ci.go",
		".git/config.go",
		"node_modules/pkg/a.go",
	)
	writeFile(t, workspace, ".gitignore", "ignored.go\ndist/\n")

	requireGrepOutput(t, search, `{"pattern":"hit","glob":"*.go"}`, ".github/ci.go:1:hit\nmain.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"ignored.go"}`, "ignored.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":".git"}`, ".git/config.go:1:hit")
	requireGrepOutput(t, search, `{"pattern":"hit","path":"node_modules"}`, "node_modules/pkg/a.go:1:hit")

	writeFile(t, workspace, "lines.go", "hello\r\n中文Hello\nhello\r")
	requireGrepOutput(t, search, `{"pattern":"hello$","glob":"*.go"}`, "lines.go:1:hello")
	requireGrepOutput(t, search, `{"pattern":"hello\\r$","glob":"*.go"}`, "lines.go:3:hello\r")
	requireGrepOutput(t, search, `{"pattern":"\\bHello\\b","glob":"*.go"}`, "lines.go:2:中文Hello")
}
