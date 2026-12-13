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

func newEditor(t *testing.T, workspace *workspaces.Workspace) *builtin.EditTool {
	t.Helper()
	editor, err := builtin.NewEditTool(workspace)
	if err != nil {
		t.Fatal(err)
	}
	return editor
}

func readForEdit(t *testing.T, content string) (*builtin.EditTool, string) {
	t.Helper()
	workspace, reader := newReader(t)
	writeFile(t, workspace, "a.txt", content)
	if got := read(t, reader, `{"path":"a.txt"}`); got.IsError {
		t.Fatal(got.Output)
	}
	return newEditor(t, workspace), filepath.Join(workspace.Root(), "a.txt")
}

func edit(t *testing.T, editor *builtin.EditTool, path, oldText, newText string) tools.Result {
	t.Helper()
	return runEdit(t, editor, map[string]any{
		"path":       path,
		"old_string": oldText,
		"new_string": newText,
	})
}

func editAll(t *testing.T, editor *builtin.EditTool, oldText, newText string) tools.Result {
	t.Helper()
	return runEdit(t, editor, map[string]any{
		"path":        "a.txt",
		"old_string":  oldText,
		"new_string":  newText,
		"replace_all": true,
	})
}

func runEdit(t *testing.T, editor *builtin.EditTool, input map[string]any) tools.Result {
	t.Helper()
	args, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := editor.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEditUniqueMatch(t *testing.T) {
	editor, path := readForEdit(t, "hello world")
	if got := edit(t, editor, "a.txt", "world", "MerakCode"); got.IsError {
		t.Fatal(got.Output)
	}
	requireContent(t, path, "hello MerakCode")
}

func TestEditMissingMatch(t *testing.T) {
	editor, path := readForEdit(t, "hello")
	got := edit(t, editor, "a.txt", "world", "MerakCode")
	if !got.IsError || !strings.Contains(got.Output, "not found") {
		t.Fatalf("missing match: %+v", got)
	}
	requireContent(t, path, "hello")
}

func TestEditRequiresUniqueMatchByDefault(t *testing.T) {
	editor, path := readForEdit(t, "one one")
	got := edit(t, editor, "a.txt", "one", "two")
	if !got.IsError || !strings.Contains(got.Output, "matched 2 times") || !strings.Contains(got.Output, "replace_all=true") {
		t.Fatalf("ambiguous match: %+v", got)
	}
	requireContent(t, path, "one one")
}

func TestEditRejectsEmptyTarget(t *testing.T) {
	editor, path := readForEdit(t, "keep")
	for _, args := range []string{
		`{"path":"a.txt","new_string":"text"}`,
		`{"path":"a.txt","old_string":null,"new_string":"text"}`,
		`{"path":"a.txt","old_string":"","new_string":"text"}`,
	} {
		got, err := editor.Execute(t.Context(), json.RawMessage(args))
		if err != nil || !got.IsError || !strings.Contains(got.Output, "old_string must not be empty") {
			t.Fatalf("empty target: %+v, %v", got, err)
		}
		requireContent(t, path, "keep")
	}
}

func TestEditRequiresExplicitReplacement(t *testing.T) {
	editor, path := readForEdit(t, "keep")
	for _, args := range []string{
		`{"path":"a.txt","old_string":"keep"}`,
		`{"path":"a.txt","old_string":"keep","new_string":null}`,
	} {
		got, err := editor.Execute(t.Context(), json.RawMessage(args))
		if err != nil || !got.IsError || !strings.Contains(got.Output, "new_string is required") {
			t.Fatalf("implicit deletion: %+v, %v", got, err)
		}
		requireContent(t, path, "keep")
	}
}

func TestEditRejectsUnchangedText(t *testing.T) {
	editor, path := readForEdit(t, "keep\n")
	for _, replacement := range []string{
		"keep\n",
		"keep\r\n",
	} {
		got := edit(t, editor, "a.txt", "keep\n", replacement)
		if !got.IsError || !strings.Contains(got.Output, "must differ") {
			t.Fatalf("unchanged text: %+v", got)
		}
		requireContent(t, path, "keep\n")
	}
}

func TestEditDeletesOnlyMatchedText(t *testing.T) {
	editor, path := readForEdit(t, "before  \nremove\nafter\n")
	if got := edit(t, editor, "a.txt", "remove\n", ""); got.IsError {
		t.Fatal(got.Output)
	}
	requireContent(t, path, "before  \nafter\n")
}

func TestEditRequiresExactWhitespace(t *testing.T) {
	for _, row := range []struct {
		content string
		target  string
	}{
		{
			"foo  \n",
			"foo\n",
		},
		{
			"a\n\nb\n",
			"  \n",
		},
	} {
		editor, path := readForEdit(t, row.content)
		got := edit(t, editor, "a.txt", row.target, "replacement")
		if !got.IsError || !strings.Contains(got.Output, "not found") || !strings.Contains(got.Output, "call read") {
			t.Fatalf("whitespace mismatch for %q: %+v", row.target, got)
		}
		requireContent(t, path, row.content)
	}
}

func TestEditRequiresRead(t *testing.T) {
	workspace := newWorkspace(t)
	writeFile(t, workspace, "a.txt", "original")
	got := edit(t, newEditor(t, workspace), "a.txt", "original", "blind")
	if !got.IsError || !strings.Contains(got.Output, "call read first") {
		t.Fatalf("unread file: %+v", got)
	}
	requireContent(t, filepath.Join(workspace.Root(), "a.txt"), "original")
	if workspace.CheckEditable("a.txt") == nil {
		t.Fatal("a rejected edit must not record a read")
	}
}

func TestEditRejectsExternalChangeBeforeMatching(t *testing.T) {
	editor, path := readForEdit(t, "original")
	if err := os.WriteFile(path, []byte("external update"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := edit(t, editor, "a.txt", "original", "replacement")
	if !got.IsError || !strings.Contains(got.Output, "call read again") {
		t.Fatalf("stale file: %+v", got)
	}
	requireContent(t, path, "external update")
}

func TestEditRejectsExternalChangeBeforeWrite(t *testing.T) {
	editor, path := readForEdit(t, "original")
	ctx := &triggerAfterChecks{
		Context:   t.Context(),
		remaining: 2,
		onTrigger: func() {
			if err := os.WriteFile(path, []byte("external update"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	args := json.RawMessage(`{"path":"a.txt","old_string":"original","new_string":"replacement"}`)
	got, err := editor.Execute(ctx, args)
	if err != nil || ctx.remaining != 0 || !got.IsError || !strings.Contains(got.Output, "call read again") {
		t.Fatalf("mid-edit external change: %+v, %v (remaining %d)", got, err, ctx.remaining)
	}
	requireContent(t, path, "external update")
}

func TestEditRefreshesSnapshot(t *testing.T) {
	workspace, reader := newReader(t)
	const name = "nested/a.txt"
	path := filepath.Join(workspace.Root(), name)
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, workspace, name, "one")
	if got := read(t, reader, `{"path":"nested/a.txt"}`); got.IsError {
		t.Fatal(got.Output)
	}
	editor := newEditor(t, workspace)
	if got := edit(t, editor, name, "one", "second"); got.IsError {
		t.Fatal(got.Output)
	}
	got := edit(t, editor, path, "second", "third")
	if got.IsError || !strings.HasPrefix(got.Output, "edited nested/a.txt") {
		t.Fatalf("consecutive edit by absolute path: %+v", got)
	}
	requireContent(t, path, "third")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected directory contents: %v, %v", entries, err)
	}
}

func TestEditRequiresExistingFile(t *testing.T) {
	workspace := newWorkspace(t)
	editor := newEditor(t, workspace)
	if err := os.Mkdir(filepath.Join(workspace.Root(), "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		path    string
		message string
	}{
		{
			"missing",
			"does not exist",
		},
		{
			".",
			"not a regular file",
		},
		{
			"dir",
			"not a regular file",
		},
	} {
		got := edit(t, editor, row.path, "old", "new")
		if !got.IsError || !strings.Contains(got.Output, row.message) {
			t.Errorf("edit %q: %+v", row.path, got)
		}
	}
	requireMissing(t, filepath.Join(workspace.Root(), "missing"))
}

func TestEditRejectsNamedPipe(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires a POSIX named pipe")
	}
	workspace := newWorkspace(t)
	if err := exec.Command("mkfifo", filepath.Join(workspace.Root(), "pipe")).Run(); err != nil {
		t.Fatal(err)
	}
	got := edit(t, newEditor(t, workspace), "pipe", "old", "new")
	if !got.IsError || !strings.Contains(got.Output, "not a regular file") {
		t.Fatalf("named pipe: %+v", got)
	}
}

func TestEditInputByteLimit(t *testing.T) {
	const limit = 4 << 20
	padding := strings.Repeat("é", (limit-2)/2)
	editor, path := readForEdit(t, "ab"+padding)
	if got := edit(t, editor, "a.txt", "ab", "cd"); got.IsError {
		t.Fatal(got.Output)
	}
	requireContent(t, path, "cd"+padding)

	oversized := "abc" + padding
	editor, path = readForEdit(t, oversized)
	got := edit(t, editor, "a.txt", "abc", "")
	if !got.IsError || !strings.Contains(got.Output, "4194304") {
		t.Fatalf("oversized input: %+v", got)
	}
	requireContent(t, path, oversized)
}

func TestEditRejectsOversizedOutput(t *testing.T) {
	editor, path := readForEdit(t, "a!")
	got := edit(t, editor, "a.txt", "a", strings.Repeat("é", 2<<20))
	if !got.IsError || !strings.Contains(got.Output, "4194305") || !strings.Contains(got.Output, "4194304") {
		t.Fatalf("oversized output: %+v", got)
	}
	requireContent(t, path, "a!")
}

func TestEditRejectsBinaryAnywhere(t *testing.T) {
	for _, content := range []string{
		"text\x00",
		"text" + strings.Repeat("x", 508) + "\x00",
	} {
		workspace := newWorkspace(t)
		if got := write(t, newWriter(t, workspace), "binary", content); got.IsError {
			t.Fatal(got.Output)
		}
		got := edit(t, newEditor(t, workspace), "binary", "text", "replacement")
		if !got.IsError || !strings.Contains(got.Output, "binary file") {
			t.Fatalf("NUL at byte %d: %+v", len(content), got)
		}
		requireContent(t, filepath.Join(workspace.Root(), "binary"), content)
	}
}

func TestEditPreservesPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX permission bits")
	}
	workspace, reader := newReader(t)
	path := filepath.Join(workspace.Root(), "script")
	writeFile(t, workspace, "script", "echo old\n")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := read(t, reader, `{"path":"script"}`); got.IsError {
		t.Fatal(got.Output)
	}
	if got := edit(t, newEditor(t, workspace), "script", "old", "new"); got.IsError {
		t.Fatal(got.Output)
	}
	requireContent(t, path, "echo new\n")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("file permissions = %o, want 0755", info.Mode().Perm())
	}
}

func TestEditReportsAmbiguousLines(t *testing.T) {
	const content = "item\nkeep\nitem\nkeep\nitem\n"
	editor, path := readForEdit(t, content)
	got := runEdit(t, editor, map[string]any{
		"path":        "a.txt",
		"old_string":  "item",
		"new_string":  "new",
		"replace_all": false,
	})
	if !got.IsError || !strings.Contains(got.Output, "matched 3 times (lines 1, 3, 5)") {
		t.Fatalf("ambiguous lines: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditReportsMatchStart(t *testing.T) {
	editor, path := readForEdit(t, "header\nold\nblock\ntail")
	got := edit(t, editor, "a.txt", "old\nblock", "new")
	if got.IsError || got.Output != "edited a.txt (1 replacement at line 2)" {
		t.Fatalf("single edit summary: %+v", got)
	}
	requireContent(t, path, "header\nnew\ntail")
}

func TestEditReplaceAll(t *testing.T) {
	editor, path := readForEdit(t, "item\nkeep\nitem\nkeep\nitem\n")
	got := editAll(t, editor, "item\n", "new\nline\n")
	if got.IsError || got.Output != "edited a.txt (3 replacements at lines 1, 3, 5)" {
		t.Fatalf("batch edit: %+v", got)
	}
	requireContent(t, path, "new\nline\nkeep\nnew\nline\nkeep\nnew\nline\n")
}

func TestEditLimitsReportedLines(t *testing.T) {
	const lines = "lines 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20 (+5 more)"
	content := strings.Repeat("x\n", 25)
	editor, path := readForEdit(t, content)
	got := edit(t, editor, "a.txt", "x", "y")
	if !got.IsError || !strings.Contains(got.Output, "matched 25 times ("+lines+")") {
		t.Fatalf("ambiguous matches: %+v", got)
	}
	requireContent(t, path, content)
	got = editAll(t, editor, "x", "y")
	if got.IsError || got.Output != "edited a.txt (25 replacements at "+lines+")" {
		t.Fatalf("batch summary: %+v", got)
	}
	requireContent(t, path, strings.Repeat("y\n", 25))
}

func TestEditRejectsOversizedBatch(t *testing.T) {
	content := strings.Repeat("a", 3<<20)
	editor, path := readForEdit(t, content)
	got := editAll(t, editor, "aa", "bbb")
	if !got.IsError || !strings.Contains(got.Output, "4718592") {
		t.Fatalf("oversized batch: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditPreservesWindowsText(t *testing.T) {
	editor, path := readForEdit(t, "\ufefffirst\r\nsecond\r\ntail  \r\n")
	got := edit(t, editor, "a.txt", "first\nsecond", "one\ntwo")
	if got.IsError {
		t.Fatal(got.Output)
	}
	requireContent(t, path, "\ufeffone\r\ntwo\r\ntail  \r\n")
}

func TestEditKeepsLFWithWindowsReplacement(t *testing.T) {
	for _, prefix := range []string{
		"",
		"\ufeff",
	} {
		editor, path := readForEdit(t, prefix+"first\ntail\n")
		got := edit(t, editor, "a.txt", "first", prefix+"one\r\ntwo")
		if got.IsError {
			t.Fatal(got.Output)
		}
		requireContent(t, path, prefix+"one\ntwo\ntail\n")
	}
}

func TestEditUsesDominantLineEnding(t *testing.T) {
	for _, row := range []struct {
		name  string
		input string
		want  string
	}{
		{
			"LF",
			"a\r\nb\nc\nd\n",
			"a\nB\nc\nd\n",
		},
		{
			"CRLF",
			"a\r\nb\r\nc\r\nd\n",
			"a\r\nB\r\nc\r\nd\r\n",
		},
		{
			"tie",
			"a\r\nb\n",
			"a\nB\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			editor, path := readForEdit(t, row.input)
			if got := edit(t, editor, "a.txt", "b", "B"); got.IsError {
				t.Fatal(got.Output)
			}
			requireContent(t, path, row.want)
		})
	}
}

func TestEditCountsBOMInOutputLimit(t *testing.T) {
	content := "\ufeffa" + strings.Repeat("x", (4<<20)-4)
	editor, path := readForEdit(t, content)
	got := edit(t, editor, "a.txt", "a", "ab")
	if !got.IsError || !strings.Contains(got.Output, "4194305") {
		t.Fatalf("BOM size: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditCountsRestoredCRLFInOutputLimit(t *testing.T) {
	// Two extra CRLFs need four bytes, but only three bytes remain.
	content := "a\r\na\r\n" + strings.Repeat("x", (4<<20)-9)
	editor, path := readForEdit(t, content)
	got := editAll(t, editor, "a\n", "b\n\n")
	if !got.IsError || !strings.Contains(got.Output, "4194305") {
		t.Fatalf("CRLF size: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditPreservesOneBOM(t *testing.T) {
	const header = "\ufeff"
	for _, row := range []struct {
		name    string
		oldText string
		newText string
	}{
		{
			"neither",
			"first",
			"new",
		},
		{
			"both",
			header + "first",
			header + "new",
		},
		{
			"target only",
			header + "first",
			"new",
		},
		{
			"replacement only",
			"first",
			header + "new",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			editor, path := readForEdit(t, header+"first\ntail")
			if got := edit(t, editor, "a.txt", row.oldText, row.newText); got.IsError {
				t.Fatal(got.Output)
			}
			requireContent(t, path, header+"new\ntail")
		})
	}
}

func TestEditRejectsUnchangedTextAfterBOMRemoval(t *testing.T) {
	const content = "\ufefffirst\ntail"
	editor, path := readForEdit(t, content)
	got := edit(t, editor, "a.txt", "\ufefffirst", "first")
	if !got.IsError || !strings.Contains(got.Output, "must differ") {
		t.Fatalf("unchanged after BOM removal: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditRejectsBOMOnlyTarget(t *testing.T) {
	const content = "\ufefffirst\ntail"
	editor, path := readForEdit(t, content)
	got := edit(t, editor, "a.txt", "\ufeff", "")
	if !got.IsError || !strings.Contains(got.Output, "old_string must not be empty") {
		t.Fatalf("BOM-only target: %+v", got)
	}
	requireContent(t, path, content)
}

func TestEditRequiresWorkspace(t *testing.T) {
	if editor, err := builtin.NewEditTool(nil); err == nil || editor != nil {
		t.Fatalf("expected a constructor error, got %v, %v", editor, err)
	}
}

func TestEditToolDefinition(t *testing.T) {
	editor, path := readForEdit(t, "old")
	pool := tools.NewPool()
	if err := pool.Register(editor); err != nil {
		t.Fatal(err)
	}
	definition := pool.Definitions()[0]
	if definition.Name != "edit" {
		t.Fatalf("registered name = %q", definition.Name)
	}
	for _, word := range []string{
		"exact",
		"read",
		"replace_all",
		"empty",
		"delete",
		"crlf",
		"bom",
		"binary",
		"4 mib",
	} {
		if !strings.Contains(strings.ToLower(definition.Description), word) {
			t.Errorf("missing %q in edit description", word)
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
			"old_string",
			"new_string",
		}) || len(schema.Properties) != 4 {
		t.Fatalf("unexpected edit schema: %s", definition.Parameters)
	}
	for name, kind := range map[string]string{
		"path":        "string",
		"old_string":  "string",
		"new_string":  "string",
		"replace_all": "boolean",
	} {
		if field := schema.Properties[name]; field.Type != kind || field.Description == "" {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
	got, err := pool.Execute(t.Context(), "edit", json.RawMessage(`{"path":"a.txt","old_string":"old","new_string":"new"}`))
	if err != nil || got.IsError || got.Output != "edited a.txt (1 replacement at line 1)" {
		t.Fatalf("registered edit: %+v, %v", got, err)
	}
	requireContent(t, path, "new")
}

func TestEditRejectsInvalidPath(t *testing.T) {
	workspace := newWorkspace(t)
	editor := newEditor(t, workspace)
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
		got := edit(t, editor, row.path, "old", "new")
		if !got.IsError || !strings.Contains(got.Output, row.message) {
			t.Errorf("invalid path %q: %+v", row.path, got)
		}
	}
}

func TestEditRejectsOutsideSymlink(t *testing.T) {
	workspace := newWorkspace(t)
	target := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(workspace.Root(), "link")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	got := edit(t, newEditor(t, workspace), "link", "old", "new")
	if !got.IsError || !strings.Contains(got.Output, "outside workspace") {
		t.Fatalf("outside symlink: %+v", got)
	}
	requireContent(t, target, "old")
}

func TestEditMalformedArguments(t *testing.T) {
	editor, path := readForEdit(t, "old")
	got, err := editor.Execute(t.Context(), json.RawMessage("{bad"))
	if err != nil || !got.IsError || !strings.Contains(got.Output, "invalid tool arguments") {
		t.Fatalf("malformed arguments: %+v, %v", got, err)
	}
	requireContent(t, path, "old")
}

func TestEditCanceled(t *testing.T) {
	editor, path := readForEdit(t, "old")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := editor.Execute(ctx, json.RawMessage(`{"path":"a.txt","old_string":"old","new_string":"new"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) {
		t.Fatalf("canceled edit: %+v, %v", got, err)
	}
	requireContent(t, path, "old")
}

// triggerAfterChecks runs onTrigger once the Nth live ctx.Err check succeeds.
type triggerAfterChecks struct {
	context.Context
	remaining int
	onTrigger func()
}

func (c *triggerAfterChecks) Err() error {
	err := c.Context.Err()
	if err == nil && c.remaining > 0 {
		c.remaining--
		if c.remaining == 0 && c.onTrigger != nil {
			c.onTrigger()
		}
	}
	return err
}

func TestEditCanceledAfterStart(t *testing.T) {
	editor, path := readForEdit(t, "old")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel after the first search check so Execute reaches the pre-write cancellation check.
	checkCtx := &triggerAfterChecks{
		Context:   ctx,
		remaining: 2,
		onTrigger: cancel,
	}
	args := json.RawMessage(`{"path":"a.txt","old_string":"old","new_string":"new"}`)
	got, err := editor.Execute(checkCtx, args)
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) || checkCtx.remaining != 0 {
		t.Fatalf("interrupted edit: %+v, %v (remaining %d)", got, err, checkCtx.remaining)
	}
	requireContent(t, path, "old")
}

func TestEditCanceledDuringSearch(t *testing.T) {
	content := strings.Repeat("item\n", 10000)
	editor, path := readForEdit(t, content)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// With replace_all=false, finishing the scan would return a tool error instead of context.Canceled.
	checkCtx := &triggerAfterChecks{
		Context:   ctx,
		remaining: 2,
		onTrigger: cancel,
	}
	args := json.RawMessage(`{"path":"a.txt","old_string":"item","new_string":"new"}`)
	got, err := editor.Execute(checkCtx, args)
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) || checkCtx.remaining != 0 {
		t.Fatalf("interrupted search: %+v, %v (remaining %d)", got, err, checkCtx.remaining)
	}
	requireContent(t, path, content)
}
