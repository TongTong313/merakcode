package builtin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

const maxGlobResults = 200

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

type globMatch struct {
	relativePath string
	modTime      time.Time
}

// GlobTool finds workspace files by name, most recently modified first.
type GlobTool struct {
	workspace *workspaces.Workspace
}

var _ tools.Tool = (*GlobTool)(nil)

// NewGlobTool binds a file finder to a workspace and rejects nil.
func NewGlobTool(workspace *workspaces.Workspace) (*GlobTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &GlobTool{workspace: workspace}, nil
}

// Definition describes the glob tool to its caller.
func (g *GlobTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "glob",
		Description: "Find files in the workspace matching a glob pattern (supports *, ?, [...], {a,b}, and ** recursive segments). " +
			"Skips .git and node_modules directories unless selected as the search root. " +
			"Returns up to 200 workspace-relative paths, most recently modified first.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string",
      "description": "Glob pattern such as **/*.go, *.md, or src/**/*.{ts,tsx}."
    },
    "path": {
      "type": "string",
      "description": "Directory to search inside the workspace. Defaults to the workspace root."
    }
  },
  "required": ["pattern"],
  "additionalProperties": false
}`),
	}
}

// Execute returns workspace-relative paths matching the requested pattern.
func (g *GlobTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[globArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	pattern, err := normalizeGlobPattern(input.Pattern)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}

	// Resolve the optional directory before walking so the search stays inside the workspace.
	searchRoot := g.workspace.Root()
	trimmedPath := strings.TrimSpace(input.Path)
	searchLabel := cmp.Or(trimmedPath, ".")
	if trimmedPath != "" {
		searchRoot, err = g.workspace.ResolvePath(input.Path)
		if err != nil {
			return tools.ErrorResult("%v", err), nil
		}
	}
	info, err := os.Stat(searchRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tools.ErrorResult("directory %q does not exist", searchLabel), nil
		}
		return tools.ErrorResult("stat %q: %v", searchLabel, err), nil
	}
	if !info.IsDir() {
		return tools.ErrorResult("path %q is not a directory", searchLabel), nil
	}

	matches, err := g.walkGlobMatches(ctx, searchRoot, pattern)
	// Cancellation stops the caller's task, unlike a recoverable directory error.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return tools.Result{}, ctxErr
	}
	if err != nil {
		return tools.ErrorResult("walk %q: %v", searchLabel, err), nil
	}
	if len(matches) == 0 {
		return tools.TextResult("(no files matched)"), nil
	}

	// Order ties by the displayed path, independent of directory traversal order.
	slices.SortFunc(matches, func(left, right globMatch) int {
		return cmp.Or(
			right.modTime.Compare(left.modTime),
			cmp.Compare(left.relativePath, right.relativePath),
		)
	})

	// Limit the paths before joining. The notice is outside the byte budget.
	total := len(matches)
	lines := make([]string, min(total, maxGlobResults))
	for i := range lines {
		lines[i] = matches[i].relativePath
	}
	truncated := tools.TruncateHead(strings.Join(lines, "\n"), tools.TruncateOptions{
		MaxLines: maxGlobResults,
		MaxBytes: tools.DefaultMaxBytes,
	})
	output := truncated.Content
	if total > maxGlobResults || truncated.Truncated {
		output += fmt.Sprintf("\n[Showing %d of %d matches; narrow pattern or path to see more.]", truncated.ShownLines, total)
	}
	return tools.TextResult(output), nil
}

// walkGlobMatches collects matching files under searchRoot.
func (g *GlobTool) walkGlobMatches(ctx context.Context, searchRoot, pattern string) ([]globMatch, error) {
	var matches []globMatch
	err := filepath.WalkDir(searchRoot, func(current string, entry fs.DirEntry, entryErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entryErr != nil {
			// An unreadable root fails the request. Inaccessible children do not hide siblings.
			if current == searchRoot {
				return entryErr
			}
			return nil
		}
		if entry.IsDir() {
			// An explicitly selected search root is never pruned.
			if current != searchRoot && shouldSkipDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}

		// Filter relative to the search root before requesting file metadata.
		relativeToSearch, err := filepath.Rel(searchRoot, current)
		if err != nil || !doublestar.MatchUnvalidated(pattern, filepath.ToSlash(relativeToSearch)) {
			return nil
		}
		modTime, ok := g.entryModTime(current, entry)
		if !ok {
			return nil
		}

		// Preserve the link name and return a path the read tool can use.
		displayPath, err := g.workspace.RelPath(current)
		if err != nil {
			return nil
		}
		matches = append(matches, globMatch{relativePath: displayPath, modTime: modTime})
		return nil
	})
	return matches, err
}

// entryModTime looks up metadata only for matched files, skipping special or vanished entries.
func (g *GlobTool) entryModTime(current string, entry fs.DirEntry) (time.Time, bool) {
	if entry.Type()&fs.ModeSymlink != 0 {
		return g.symlinkModTime(current)
	}
	if !entry.Type().IsRegular() {
		return time.Time{}, false
	}
	info, err := entry.Info()
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// symlinkModTime uses the target's timestamp only for regular files inside the workspace.
func (g *GlobTool) symlinkModTime(current string) (time.Time, bool) {
	target, err := g.workspace.ResolvePath(current)
	if err != nil {
		return time.Time{}, false
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// shouldSkipDir identifies directories excluded from recursive searches.
func shouldSkipDir(name string) bool {
	return name == ".git" || name == "node_modules"
}

// normalizeGlobPattern normalizes separators and validates the pattern once before the walk.
func normalizeGlobPattern(pattern string) (string, error) {
	normalized := strings.ReplaceAll(strings.TrimSpace(pattern), "\\", "/")
	if normalized == "" {
		return "", errors.New("pattern must not be empty")
	}
	if strings.HasSuffix(normalized, "/") {
		return "", fmt.Errorf("invalid glob pattern %q: must not end with '/'", pattern)
	}

	var segments []string
	for segment := range strings.SplitSeq(normalized, "/") {
		switch segment {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf("invalid glob pattern %q: '..' is not allowed", pattern)
		}
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return "", fmt.Errorf("invalid glob pattern %q", pattern)
	}

	// Require a descendant so "a/**" cannot match a regular file named "a".
	if segments[len(segments)-1] == "**" {
		segments = append(segments, "*")
	}
	cleaned := strings.Join(segments, "/")
	if !doublestar.ValidatePattern(cleaned) {
		return "", fmt.Errorf("invalid glob pattern %q", pattern)
	}
	return cleaned, nil
}
