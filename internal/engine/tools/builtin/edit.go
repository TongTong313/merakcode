package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

const (
	maxEditFileBytes = 4 << 20 // 4 MiB for input and output.
	maxReportedLines = 20
	utf8BOM          = "\xef\xbb\xbf"
)

type editArgs struct {
	Path       string  `json:"path"`
	OldString  string  `json:"old_string"`
	NewString  *string `json:"new_string"` // Only an explicit empty string requests deletion.
	ReplaceAll bool    `json:"replace_all"`
}

// EditTool performs exact text replacements in one workspace.
type EditTool struct {
	workspace *workspaces.Workspace
}

var _ tools.Tool = (*EditTool)(nil)

// NewEditTool binds an editor to the given workspace.
func NewEditTool(workspace *workspaces.Workspace) (*EditTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &EditTool{
		workspace: workspace,
	}, nil
}

// Definition describes the edit tool to its caller.
func (e *EditTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "edit",
		Description: "Replace exact text in an existing workspace file, preserving its UTF-8 BOM and dominant line endings (CRLF or LF). " +
			"Call read first. For multiple matches, include more context or set replace_all=true. " +
			"Pass an empty new_string to delete matched text. Rejects binary files and files over 4 MiB before or after editing.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "File path relative to the workspace root, or an absolute path inside the workspace."
    },
    "old_string": {
      "type": "string",
      "description": "Non-empty exact text to find. Include surrounding lines to identify a unique match."
    },
    "new_string": {
      "type": "string",
      "description": "Replacement text. Pass an empty string to delete old_string."
    },
    "replace_all": {
      "type": "boolean",
      "description": "Replace all non-overlapping matches. Defaults to false, requiring exactly one match."
    }
  },
  "required": ["path", "old_string", "new_string"],
  "additionalProperties": false
}`),
	}
}

// Execute replaces one exact match or all non-overlapping matches in a previously read file.
func (e *EditTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[editArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if input.OldString == "" {
		return tools.ErrorResult("old_string must not be empty"), nil
	}
	if input.NewString == nil {
		return tools.ErrorResult("new_string is required"), nil
	}
	oldText := strings.ReplaceAll(input.OldString, "\r\n", "\n")
	newText := strings.ReplaceAll(*input.NewString, "\r\n", "\n")
	if oldText == newText {
		return tools.ErrorResult("new_string must differ from old_string"), nil
	}

	path, err := e.workspace.ResolvePath(input.Path)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	relative, err := e.workspace.RelPath(path)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}

	// Check the snapshot and reject special files before opening the path.
	if err := e.workspace.CheckEditable(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tools.ErrorResult("file %q does not exist", input.Path), nil
		}
		return tools.ErrorResult("%v", err), nil
	}
	raw, perm, err := readBoundedFile(path)
	if err != nil {
		return tools.ErrorResult("read %q: %v", input.Path, err), nil
	}
	if isBinarySample(raw) {
		return tools.ErrorResult("cannot edit binary file %q", input.Path), nil
	}

	// A snippet copied from the first line may include the file's BOM.
	body, hasBOM := strings.CutPrefix(string(raw), utf8BOM)
	if hasBOM {
		oldText = strings.TrimPrefix(oldText, utf8BOM)
		newText = strings.TrimPrefix(newText, utf8BOM)
		if oldText == "" {
			return tools.ErrorResult("old_string must not be empty"), nil
		}
		if oldText == newText {
			return tools.ErrorResult("new_string must differ from old_string"), nil
		}
	}
	content, useCRLF := normalizeLineEndings(body)

	total, lines, err := findExactMatches(ctx, content, oldText)
	if err != nil {
		return tools.Result{}, err
	}
	if total == 0 {
		return tools.ErrorResult("old_string not found in %q; call read to inspect the current file content", input.Path), nil
	}
	if total > 1 && !input.ReplaceAll {
		return tools.ErrorResult("old_string matched %d times (%s); provide more context or set replace_all=true",
			total, formatLineList(total, lines)), nil
	}

	// Reject oversized batches before allocating the replacement string.
	finalBytes := estimateEditedBytes(content, oldText, newText, total, useCRLF, hasBOM)
	if finalBytes > maxEditFileBytes {
		return tools.ErrorResult("edited file %q size %d bytes exceeds edit limit of %d bytes",
			input.Path, finalBytes, maxEditFileBytes), nil
	}

	// Default mode has exactly one match, so both modes use the same replacement.
	updated := restoreLineEndings(strings.ReplaceAll(content, oldText, newText), useCRLF)
	if hasBOM {
		updated = utf8BOM + updated
	}

	// Recheck cancellation and disk changes just before replacing the file.
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	if err := e.workspace.CheckEditable(path); err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if err := writeFileAtomic(path, []byte(updated), perm); err != nil {
		return tools.ErrorResult("write %q: %v", input.Path, err), nil
	}
	e.workspace.RecordWrite(path, nil)

	noun := "replacement"
	if total > 1 {
		noun = "replacements"
	}
	return tools.TextResult(fmt.Sprintf("edited %s (%d %s at %s)", relative, total, noun, formatLineList(total, lines))), nil
}

// readBoundedFile limits the read even if the file grows and closes it before replacement.
func readBoundedFile(path string) ([]byte, fs.FileMode, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()

	// Use the opened file for both the size check and the permissions to preserve.
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("path is not a regular file")
	}
	if info.Size() > maxEditFileBytes {
		return nil, 0, fmt.Errorf("file size %d bytes exceeds limit of %d bytes", info.Size(), maxEditFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxEditFileBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxEditFileBytes {
		return nil, 0, fmt.Errorf("file size exceeds limit of %d bytes", maxEditFileBytes)
	}
	return data, info.Mode().Perm(), nil
}

// normalizeLineEndings converts CRLF to LF and reports whether CRLF was the majority.
func normalizeLineEndings(text string) (content string, useCRLF bool) {
	crlfCount := strings.Count(text, "\r\n")
	if crlfCount == 0 {
		return text, false
	}
	bareLFCount := strings.Count(text, "\n") - crlfCount
	return strings.ReplaceAll(text, "\r\n", "\n"), crlfCount > bareLFCount
}

// restoreLineEndings expands LF to CRLF for Windows text.
func restoreLineEndings(text string, useCRLF bool) string {
	if useCRLF {
		return strings.ReplaceAll(text, "\n", "\r\n")
	}
	return text
}

// estimateEditedBytes counts output bytes after restoring the file's newlines and header.
func estimateEditedBytes(content, oldText, newText string, total int, useCRLF, hasBOM bool) int64 {
	size := int64(len(content)) + int64(total)*(int64(len(newText))-int64(len(oldText)))
	if useCRLF {
		// Each LF in the edited body needs one extra byte for the CR.
		lineDelta := strings.Count(newText, "\n") - strings.Count(oldText, "\n")
		size += int64(strings.Count(content, "\n")) + int64(total)*int64(lineDelta)
	}
	if hasBOM {
		size += int64(len(utf8BOM))
	}
	return size
}

// findExactMatches counts non-overlapping matches and keeps at most maxReportedLines start lines.
func findExactMatches(ctx context.Context, content, target string) (total int, lines []int, err error) {
	line := 1
	for content != "" {
		// Check cancellation periodically even for millions of short matches.
		if total%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return 0, nil, err
			}
		}
		before, remaining, found := strings.Cut(content, target)
		if !found {
			break
		}
		if len(lines) < maxReportedLines {
			line += strings.Count(before, "\n")
			lines = append(lines, line)
			line += strings.Count(target, "\n")
		}
		total++
		content = remaining
	}
	return total, lines, nil
}

// formatLineList reports match start lines and how many were omitted.
func formatLineList(total int, lines []int) string {
	if len(lines) == 1 {
		return "line " + strconv.Itoa(lines[0])
	}
	parts := make([]string, len(lines))
	for i, line := range lines {
		parts[i] = strconv.Itoa(line)
	}
	summary := "lines " + strings.Join(parts, ", ")
	if total > len(lines) {
		summary += fmt.Sprintf(" (+%d more)", total-len(lines))
	}
	return summary
}
