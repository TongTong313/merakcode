package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

func newWorkspace(t *testing.T) *workspaces.Workspace {
	t.Helper()
	workspace, err := workspaces.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return workspace
}

func newReader(t *testing.T) (*workspaces.Workspace, *builtin.ReadTool) {
	t.Helper()
	workspace := newWorkspace(t)
	reader, err := builtin.NewReadTool(workspace)
	if err != nil {
		t.Fatal(err)
	}
	return workspace, reader
}

func writeFile(t *testing.T, workspace *workspaces.Workspace, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workspace.Root(), name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, reader *builtin.ReadTool, args string) tools.Result {
	t.Helper()
	result, err := reader.Execute(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReadPage(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n")
	got := read(t, reader, `{"path":"notes","offset":3,"limit":4}`)
	want := "3: c\n4: d\n5: e\n6: f\n[Showing lines 3-6. More content remains; call read with offset=7 to continue.]"
	if got.IsError || got.Output != want {
		t.Fatalf("unexpected page: %+v", got)
	}
	got = read(t, reader, `{"path":"notes","offset":7,"limit":4}`)
	if got.IsError || got.Output != "7: g\n8: h\n9: i\n10: j" {
		t.Fatalf("unexpected final page: %+v", got)
	}
}

func TestReadOffsetPastEnd(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", strings.Repeat("line\n", 10))
	got := read(t, reader, `{"path":"notes","offset":99}`)
	if !got.IsError || !strings.Contains(got.Output, "10 lines") {
		t.Fatalf("missing actual line count: %+v", got)
	}
}

func TestReadRejectsNegativePagination(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", "one")
	for _, field := range []string{
		"offset",
		"limit",
	} {
		got := read(t, reader, `{"path":"notes","`+field+`":-1}`)
		if !got.IsError || !strings.Contains(got.Output, field) {
			t.Errorf("negative %s: %+v", field, got)
		}
	}
}

func TestReadLineLimit(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", strings.Repeat("x\n", 2005))
	for _, args := range []string{
		`{"path":"notes","limit":5000}`,
		`{"path":"notes","offset":0,"limit":0}`,
	} {
		got := read(t, reader, args)
		if got.IsError || !strings.HasPrefix(got.Output, "1: x\n") ||
			!strings.HasSuffix(got.Output, "\n2000: x\n[Showing lines 1-2000. More content remains; call read with offset=2001 to continue.]") {
			t.Fatalf("wrong page for %s (%d output bytes)", args, len(got.Output))
		}
	}
}

func TestReadByteBudget(t *testing.T) {
	workspace, reader := newReader(t)
	line := strings.Repeat("a界", 1000)
	prefix := strings.Repeat(line+"\n", 12)
	// Twelve numbered lines use 48,050 bytes. Line 13 has 3,145 bytes left after its prefix and separator.
	exactFit := strings.Repeat("界", 1000) + strings.Repeat("a", 145)
	for _, tail := range []string{
		line,
		strings.Repeat(line+"\n", 4),
		exactFit + "x",
	} {
		writeFile(t, workspace, "notes", prefix+tail)
		got := read(t, reader, `{"path":"notes"}`)
		body, hint, ok := strings.Cut(got.Output, "\n[")
		if got.IsError || !ok || len(body) != 48050 || !strings.HasSuffix(body, "\n12: "+line) ||
			hint != "Showing lines 1-12. More content remains; call read with offset=13 to continue.]" {
			t.Fatalf("wrong byte-limited page (%d body bytes, hint %q)", len(body), hint)
		}
		got = read(t, reader, `{"path":"notes","offset":13,"limit":1}`)
		first, _, _ := strings.Cut(tail, "\n")
		if got.IsError || !strings.HasPrefix(got.Output, "13: "+first) {
			t.Fatal("continuation lost the first omitted line")
		}
	}
	writeFile(t, workspace, "notes", prefix+exactFit)
	got := read(t, reader, `{"path":"notes"}`)
	if got.IsError || len(got.Output) != 51200 || !strings.HasSuffix(got.Output, "\n13: "+exactFit) {
		t.Fatal("a page of exactly 50 KiB should fit without a continuation")
	}
}

func TestReadLongLines(t *testing.T) {
	workspace, reader := newReader(t)
	full := strings.Repeat("🙂", 2000)
	for _, line := range []string{
		strings.Repeat("界", 5000),
		strings.Repeat("🙂", 32000),
	} {
		writeFile(t, workspace, "notes", line+"\r\n"+full+"\r\n\nend")
		got := read(t, reader, `{"path":"notes"}`)
		want := "1: " + string([]rune(line)[:2000]) + "... [line truncated]\n2: " + full + "\n3: \n4: end"
		if got.IsError || got.Output != want {
			t.Fatalf("incorrect long-line output (%d bytes)", len(got.Output))
		}
		got = read(t, reader, `{"path":"notes","offset":2}`)
		if got.IsError || got.Output != "2: "+full+"\n3: \n4: end" {
			t.Fatal("skipping a long line lost the next line boundary")
		}
	}
}

func TestReadBinarySample(t *testing.T) {
	workspace, reader := newReader(t)
	prefix := strings.Repeat("x", 511)
	writeFile(t, workspace, "notes", prefix+"\x00tail")
	got := read(t, reader, `{"path":"notes"}`)
	if !got.IsError || !strings.Contains(got.Output, "binary") || !strings.Contains(got.Output, "516 bytes") {
		t.Fatalf("unexpected binary result: %+v", got)
	}
	writeFile(t, workspace, "notes", prefix+"y\x00tail")
	got = read(t, reader, `{"path":"notes"}`)
	if got.IsError || got.Output != "1: "+prefix+"y\x00tail" {
		t.Fatal("the binary sample must stop at 512 bytes")
	}
}

func TestReadEmptyFile(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "empty", "")
	got := read(t, reader, `{"path":"empty"}`)
	if got.IsError || got.Output != "(empty file)" {
		t.Fatalf("unexpected empty file: %+v", got)
	}
	got = read(t, reader, `{"path":"empty","offset":5}`)
	if !got.IsError || !strings.Contains(got.Output, "0 lines") {
		t.Fatalf("unexpected empty page: %+v", got)
	}
}

func TestReadPathErrors(t *testing.T) {
	_, reader := newReader(t)
	for _, row := range []struct {
		path    string
		message string
	}{
		{
			".",
			"use glob",
		},
		{
			"missing",
			"does not exist",
		},
		{
			"../escape.txt",
			"outside workspace",
		},
		{
			"",
			"invalid workspace path",
		},
	} {
		got := read(t, reader, `{"path":"`+row.path+`"}`)
		if !got.IsError || !strings.Contains(got.Output, row.message) {
			t.Errorf("read %q: %+v", row.path, got)
		}
	}
}

func TestReadRejectsNamedPipe(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires a POSIX named pipe")
	}
	workspace, reader := newReader(t)
	if err := exec.Command("mkfifo", filepath.Join(workspace.Root(), "pipe")).Run(); err != nil {
		t.Fatal(err)
	}
	got := read(t, reader, `{"path":"pipe"}`)
	if !got.IsError || !strings.Contains(got.Output, "not a regular file") {
		t.Fatalf("unexpected pipe result: %+v", got)
	}
}

func TestReadSnapshot(t *testing.T) {
	for _, row := range []struct {
		name    string
		content string
		args    string
		success bool
	}{
		{
			"whole",
			"text",
			`{"path":"notes"}`,
			true,
		},
		{
			"page",
			"a\nb",
			`{"path":"notes","limit":1}`,
			true,
		},
		{
			"empty",
			"",
			`{"path":"notes"}`,
			true,
		},
		{
			"binary",
			"a\x00",
			`{"path":"notes"}`,
			false,
		},
		{
			"past end",
			"a",
			`{"path":"notes","offset":2}`,
			false,
		},
		{
			"empty past end",
			"",
			`{"path":"notes","offset":2}`,
			false,
		},
		{
			"invalid limit",
			"a",
			`{"path":"notes","limit":-1}`,
			false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			workspace, reader := newReader(t)
			writeFile(t, workspace, "notes", row.content)
			if workspace.CheckEditable("notes") == nil || workspace.CheckWritable("notes") == nil {
				t.Fatal("unread file permitted modification")
			}
			got := read(t, reader, row.args)
			if got.IsError == row.success {
				t.Fatalf("unexpected read result: %+v", got)
			}
			if (workspace.CheckEditable("notes") == nil) != row.success ||
				(workspace.CheckWritable("notes") == nil) != row.success {
				t.Fatal("edit and write permission should follow read success")
			}
		})
	}
}

func TestReadRequiresWorkspace(t *testing.T) {
	if reader, err := builtin.NewReadTool(nil); err == nil || reader != nil {
		t.Fatalf("expected a constructor error, got %v, %v", reader, err)
	}
}

func TestReadToolDefinition(t *testing.T) {
	workspace, reader := newReader(t)
	pool := tools.NewPool()
	if err := pool.Register(reader); err != nil {
		t.Fatal(err)
	}
	definition := pool.Definitions()[0]
	if definition.Name != "read" {
		t.Fatalf("registered name = %q", definition.Name)
	}
	for _, word := range []string{
		"UTF-8",
		"2000",
		"50 KiB",
		"offset",
		"limit",
		"write",
		"edit",
		"binary",
		"glob",
	} {
		if !strings.Contains(definition.Description, word) {
			t.Fatalf("missing %q in read description", word)
		}
	}
	var schema struct {
		Type                 string
		Required             []string
		AdditionalProperties *bool
		Properties           map[string]struct {
			Type        string
			Description string
			Minimum     int
			Maximum     int
		}
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || len(schema.Required) != 1 || schema.Required[0] != "path" ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 3 {
		t.Fatalf("unexpected read schema: %s", definition.Parameters)
	}
	for name, kind := range map[string]string{
		"path":   "string",
		"offset": "integer",
		"limit":  "integer",
	} {
		field := schema.Properties[name]
		if field.Type != kind || field.Description == "" || (kind == "integer" && field.Minimum != 1) {
			t.Errorf("unexpected schema for %s: %+v", name, field)
		}
	}
	if schema.Properties["limit"].Maximum != 2000 {
		t.Fatal("limit should advertise the 2000-line cap")
	}
	writeFile(t, workspace, "notes", "hello")
	got, err := pool.Execute(t.Context(), "read", json.RawMessage(`{"path":"notes"}`))
	if err != nil || got.IsError || got.Output != "1: hello" {
		t.Fatalf("registered read: %+v, %v", got, err)
	}
}

func TestReadCanceled(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", "hello")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := reader.Execute(ctx, json.RawMessage(`{"path":"notes"}`))
	if !errors.Is(err, context.Canceled) || got != (tools.Result{}) || workspace.CheckEditable("notes") == nil {
		t.Fatalf("canceled read: %+v, %v", got, err)
	}
}

// cancelAfterStart simulates cancellation just after a caller observes a live context.
type cancelAfterStart struct {
	context.Context
	cancel context.CancelFunc
}

func (c cancelAfterStart) Err() error {
	err := c.Context.Err()
	c.cancel()
	return err
}

func TestReadCanceledAfterStart(t *testing.T) {
	for _, row := range []struct {
		name    string
		content string
		args    string
	}{
		{
			"long line",
			strings.Repeat("x", 200000),
			`{"path":"notes"}`,
		},
		{
			"skip long line",
			strings.Repeat("x", 200000) + "\nnext",
			`{"path":"notes","offset":2}`,
		},
		{
			"empty",
			"",
			`{"path":"notes"}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			workspace, reader := newReader(t)
			writeFile(t, workspace, "notes", row.content)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			got, err := reader.Execute(cancelAfterStart{
				Context: ctx,
				cancel:  cancel,
			}, json.RawMessage(row.args))
			if !errors.Is(err, context.Canceled) || got != (tools.Result{}) || workspace.CheckEditable("notes") == nil {
				t.Fatalf("interrupted read returned %d bytes, error %v", len(got.Output), err)
			}
		})
	}
}

func TestReadMalformedArguments(t *testing.T) {
	_, reader := newReader(t)
	got := read(t, reader, "{bad")
	if !got.IsError || !strings.Contains(got.Output, "invalid tool arguments") {
		t.Fatalf("expected a recoverable argument error: %+v", got)
	}
}

func TestReadNumberedText(t *testing.T) {
	workspace, reader := newReader(t)
	writeFile(t, workspace, "notes", "first\r\n中文\nlast")
	got := read(t, reader, `{"path":"notes"}`)
	if got.IsError || got.Output != "1: first\n2: 中文\n3: last" {
		t.Fatalf("unexpected read result: %+v", got)
	}
}
