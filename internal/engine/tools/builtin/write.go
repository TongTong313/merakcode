package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

const (
	maxWriteBytes   = 2 << 20 // 2 MiB
	defaultFilePerm = fs.FileMode(0o644)
	defaultDirPerm  = fs.FileMode(0o755)
)

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

// WriteTool creates new files or overwrites previously read files in one workspace.
type WriteTool struct {
	workspace *workspaces.Workspace
}

var _ tools.Tool = (*WriteTool)(nil)

// NewWriteTool binds a writer to the given workspace.
func NewWriteTool(workspace *workspaces.Workspace) (*WriteTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &WriteTool{
		workspace: workspace,
	}, nil
}

// Definition describes the write tool to its caller.
func (w *WriteTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "write",
		Description: "Create a new file or completely overwrite an existing file in the workspace, " +
			"creating missing parent directories as needed. " +
			"Read an existing file before overwriting it. " +
			"Prefer edit for partial changes to existing files. " +
			"Content is limited to 2 MiB.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "File path relative to the workspace root, or an absolute path inside the workspace."
    },
    "content": {
      "type": "string",
      "description": "Full UTF-8 file content to write. Pass an empty string to create or truncate to an empty file."
    }
  },
  "required": ["path", "content"],
  "additionalProperties": false
}`),
	}
}

// Execute validates workspace rules and atomically writes the full file content.
func (w *WriteTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[writeArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if input.Content == nil {
		return tools.ErrorResult("content is required"), nil
	}
	content := *input.Content
	if len(content) > maxWriteBytes {
		return tools.ErrorResult("content size %d bytes exceeds limit of %d bytes; split the file or use edit", len(content), maxWriteBytes), nil
	}
	path, err := w.workspace.ResolvePath(input.Path)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if os.IsPathSeparator(input.Path[len(input.Path)-1]) {
		return tools.ErrorResult("path %q is a directory path, not a file", input.Path), nil
	}
	relative, err := w.workspace.RelPath(path)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}

	// Inspect the target before replacement so an overwrite preserves its permissions.
	action := "created"
	perm := defaultFilePerm
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return tools.ErrorResult("path %q is a directory", input.Path), nil
		}
		action = "updated"
		perm = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return tools.ErrorResult("stat %q: %v", input.Path, err), nil
	}
	if err := w.workspace.CheckWritable(path); err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	// Honor cancellation after validation, before creating directories or files.
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	if action == "created" {
		if err := os.MkdirAll(filepath.Dir(path), defaultDirPerm); err != nil {
			return tools.ErrorResult("create parent directory for %q: %v", input.Path, err), nil
		}
	}
	if err := writeFileAtomic(path, []byte(content), perm); err != nil {
		return tools.ErrorResult("write %q: %v", input.Path, err), nil
	}
	w.workspace.RecordWrite(path, nil)
	return tools.TextResult(fmt.Sprintf("%s %s (%d lines, %d bytes)", action, relative, countLines(content), len(content))), nil
}

// writeFileAtomic writes data via a temporary file in the target directory and renames it into place.
func writeFileAtomic(targetPath string, data []byte, perm fs.FileMode) (err error) {
	temp, err := os.CreateTemp(filepath.Dir(targetPath), ".merak-tmp-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			// Clear any read-only attribute applied by Chmod so cleanup succeeds on Windows.
			_ = os.Chmod(tempPath, defaultFilePerm)
			_ = os.Remove(tempPath)
		}
	}()

	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Chmod(perm); err != nil {
		return err
	}
	// Close the handle before renaming so replacing an existing file succeeds on Windows.
	closed = true
	if err = temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, targetPath)
}

// countLines counts logical lines in text to match read's line numbering.
func countLines(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		lines++
	}
	return lines
}
