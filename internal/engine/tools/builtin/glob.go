package builtin

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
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
	workspace   *workspaces.Workspace
	ripgrepPath string
}

var _ tools.Tool = (*GlobTool)(nil)

// NewGlobTool requires a workspace and uses ripgrep only for an absolute executable path.
// An empty or unusable path selects the built-in Go walker.
func NewGlobTool(workspace *workspaces.Workspace, ripgrepPath string) (*GlobTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &GlobTool{
		workspace:   workspace,
		ripgrepPath: strings.TrimSpace(ripgrepPath),
	}, nil
}

// Definition describes the glob tool to its caller.
func (g *GlobTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "glob",
		Description: "Find files in the workspace matching a glob pattern (supports *, ?, [...], {a,b}, and ** recursive segments). " +
			"Uses ripgrep when available (respecting .gitignore) and falls back to a built-in matcher without .gitignore support. " +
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

	matches, usedRipgrep := g.searchWithRipgrep(ctx, searchRoot, pattern)
	if !usedRipgrep && ctx.Err() == nil {
		matches, err = g.walkGlobMatches(ctx, searchRoot, pattern)
	}
	// Cancellation takes precedence over partial results and traversal errors.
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

// searchWithRipgrep returns false when the Go walker should retry the search.
func (g *GlobTool) searchWithRipgrep(
	ctx context.Context,
	searchRoot, pattern string,
) ([]globMatch, bool) {
	// Never let os/exec look up a program name on PATH.
	if !filepath.IsAbs(g.ripgrepPath) {
		return nil, false
	}

	// Positive globs override ignore rules in ripgrep. Leave pattern matching to doublestar.
	command := exec.CommandContext(
		ctx,
		g.ripgrepPath,
		"--files",
		"--hidden",
		"--no-config",
		"--null",
		"--glob=!.git",
		"--glob=!node_modules",
	)
	command.Dir = searchRoot
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false
	}
	if err := command.Start(); err != nil {
		return nil, false
	}

	var matches []globMatch
	reader := bufio.NewReader(stdout)
	for {
		// CommandContext stops the process. Discard buffered paths without more disk I/O.
		if ctx.Err() != nil {
			_ = command.Wait()
			return nil, false
		}
		record, readErr := reader.ReadString(0)
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = command.Process.Kill()
			_ = command.Wait()
			return nil, false
		}
		// Match relative to the search root before resolving links or reading metadata.
		entryPath := strings.TrimSuffix(record, "\x00")
		slashPath := strings.TrimPrefix(filepath.ToSlash(entryPath), "./")
		if slashPath == "" || !doublestar.MatchUnvalidated(pattern, slashPath) {
			continue
		}
		if match, ok := g.collectRipgrepMatch(searchRoot, slashPath); ok {
			matches = append(matches, match)
		}
	}

	err = command.Wait()
	if err == nil {
		return matches, true
	}
	// Exit code 1 means no candidates. Rescanning would reintroduce ignored files.
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return nil, true
	}
	return nil, false
}

// collectRipgrepMatch accepts only local candidates that resolve to regular workspace files.
func (g *GlobTool) collectRipgrepMatch(searchRoot, slashPath string) (globMatch, bool) {
	relativePath := filepath.FromSlash(slashPath)
	if !filepath.IsLocal(relativePath) {
		return globMatch{}, false
	}
	fullPath := filepath.Join(searchRoot, relativePath)
	modTime, ok := g.resolvedFileModTime(fullPath)
	if !ok {
		return globMatch{}, false
	}
	displayPath, err := g.workspace.RelPath(fullPath)
	if err != nil {
		return globMatch{}, false
	}
	return globMatch{
		relativePath: displayPath,
		modTime:      modTime,
	}, true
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
		matches = append(matches, globMatch{
			relativePath: displayPath,
			modTime:      modTime,
		})
		return nil
	})
	return matches, err
}

// entryModTime looks up metadata only for matched files, skipping special or vanished entries.
func (g *GlobTool) entryModTime(current string, entry fs.DirEntry) (time.Time, bool) {
	if entry.Type()&fs.ModeSymlink != 0 {
		return g.resolvedFileModTime(current)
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

// resolvedFileModTime follows links, including parent directories, and accepts only regular workspace files.
func (g *GlobTool) resolvedFileModTime(current string) (time.Time, bool) {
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
