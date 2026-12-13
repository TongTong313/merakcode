package builtin

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

// Keep enough bytes to distinguish 2000 four-byte runes from a longer line.
const maxLineCaptureBytes = (tools.DefaultMaxLineRunes + 1) * utf8.UTFMax

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

// ReadTool reads numbered lines from files in one workspace.
type ReadTool struct {
	workspace *workspaces.Workspace
}

var _ tools.Tool = (*ReadTool)(nil)

// NewReadTool binds a reader to the given workspace.
func NewReadTool(workspace *workspaces.Workspace) (*ReadTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &ReadTool{
		workspace: workspace,
	}, nil
}

// Definition describes the read tool to its caller.
func (r *ReadTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "read",
		Description: "Read a UTF-8 text file in the workspace with 1-based line numbers. " +
			"Returns up to 2000 lines or 50 KiB per call, truncating lines over 2000 characters. " +
			"Pass offset and limit to paginate. Read before using write or edit on an existing file. " +
			"Rejects binary files. Use glob to list directories.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "File path relative to the workspace root, or an absolute path inside the workspace."
    },
    "offset": {
      "type": "integer",
      "minimum": 1,
      "description": "First line to return, counting from 1. Defaults to 1."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 2000,
      "description": "Maximum number of lines to return. Defaults to 2000."
    }
  },
  "required": ["path"],
  "additionalProperties": false
}`),
	}
}

// Execute reads a workspace file with one-based line numbers.
func (r *ReadTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[readArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if input.Offset < 0 {
		return tools.ErrorResult("offset must be >= 1, got %d", input.Offset), nil
	}
	if input.Limit < 0 {
		return tools.ErrorResult("limit must be >= 1, got %d", input.Limit), nil
	}
	path, err := r.workspace.ResolvePath(input.Path)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	// Opening a FIFO may wait for a writer, so reject special files before opening.
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tools.ErrorResult("file %q does not exist", input.Path), nil
		}
		return tools.ErrorResult("stat %q: %v", input.Path, err), nil
	}
	if err := checkReadFile(input.Path, info); err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	file, err := os.Open(path)
	if err != nil {
		return tools.ErrorResult("open %q: %v", input.Path, err), nil
	}
	defer file.Close()

	// Use metadata from the opened file for validation and the read snapshot.
	info, err = file.Stat()
	if err != nil {
		return tools.ErrorResult("stat %q: %v", input.Path, err), nil
	}
	if err := checkReadFile(input.Path, info); err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	offset := cmp.Or(input.Offset, 1)
	limit := min(cmp.Or(input.Limit, tools.DefaultMaxLines), tools.DefaultMaxLines)
	page, err := readPage(ctx, file, info.Size(), offset, limit)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return tools.Result{}, ctxErr
	}
	if err != nil {
		return tools.ErrorResult("read %q: %v", input.Path, err), nil
	}
	r.workspace.RecordRead(path, info)
	return tools.TextResult(page), nil
}

// readPage samples the file type and returns one page of numbered text.
func readPage(ctx context.Context, file *os.File, size int64, offset, limit int) (string, error) {
	var sample [512]byte
	count, err := io.ReadFull(file, sample[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	if isBinarySample(sample[:count]) {
		return "", fmt.Errorf("cannot read binary file (%d bytes)", size)
	}
	if count == 0 && offset == 1 {
		return "(empty file)", nil
	}
	// Replay the sampled prefix so the first line starts at byte zero.
	reader := bufio.NewReader(io.MultiReader(bytes.NewReader(sample[:count]), file))
	var output strings.Builder
	lastShown := 0
	hasMore := false
	for line := 1; ; line++ {
		capture := maxLineCaptureBytes
		if line < offset {
			capture = 0
		}
		content, hasLine, err := readLineBounded(ctx, reader, capture)
		if err != nil {
			return "", err
		}
		if !hasLine {
			if line <= offset {
				return "", fmt.Errorf("offset %d exceeds file length (%d lines)", offset, line-1)
			}
			break
		}
		if line < offset {
			continue
		}
		content, truncated := tools.TruncateLine(content, tools.DefaultMaxLineRunes)
		if truncated {
			content += "... [line truncated]"
		}
		entry := fmt.Sprintf("%d: %s", line, content)
		if line > offset {
			// The separator and line number count toward the body budget.
			if output.Len()+1+len(entry) > tools.DefaultMaxBytes {
				hasMore = true
				break
			}
			output.WriteByte('\n')
		}
		output.WriteString(entry)
		lastShown = line
		if line-offset+1 == limit {
			if _, err := reader.Peek(1); err == nil {
				hasMore = true
			} else if !errors.Is(err, io.EOF) {
				return "", err
			}
			break
		}
	}
	if hasMore {
		fmt.Fprintf(&output, "\n[Showing lines %d-%d. More content remains; call read with offset=%d to continue.]", offset, lastShown, lastShown+1)
	}
	return output.String(), nil
}

// checkReadFile accepts regular files and directs directory requests to glob.
func checkReadFile(path string, info fs.FileInfo) error {
	if info.IsDir() {
		return fmt.Errorf("path %q is a directory; use glob to list files", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("path %q is not a regular file", path)
	}
	return nil
}

// isBinarySample identifies binary content by a NUL byte in the sampled prefix.
func isBinarySample(sample []byte) bool {
	return bytes.IndexByte(sample, 0) >= 0
}

// readLineBounded consumes a logical line, retaining only its prefix. A zero limit skips it.
func readLineBounded(ctx context.Context, reader *bufio.Reader, maxCaptureBytes int) (string, bool, error) {
	var captured []byte
	hasLine := false
	for {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		fragment, err := reader.ReadSlice('\n')
		hasLine = hasLine || len(fragment) > 0
		keep := min(len(fragment), maxCaptureBytes-len(captured))
		captured = append(captured, fragment[:keep]...)
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == nil:
			// Only a complete delimiter is removed. A bare CR at EOF is content.
			if prefix, ok := bytes.CutSuffix(captured, []byte("\n")); ok {
				captured = bytes.TrimSuffix(prefix, []byte("\r"))
			}
		case errors.Is(err, io.EOF):
		default:
			return "", false, err
		}
		return string(captured), hasLine, nil
	}
}
