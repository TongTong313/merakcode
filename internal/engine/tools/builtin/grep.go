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
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/workspaces"
)

const (
	maxGrepMatches   = 100
	maxGrepBytes     = tools.DefaultMaxBytes
	maxGrepFileBytes = 4 << 20
	maxGrepLineRunes = 300
)

var errGrepLimitReached = errors.New("grep output limit reached")

type grepArgs struct {
	Pattern         string `json:"pattern"`
	Path            string `json:"path"`
	Glob            string `json:"glob"`
	CaseInsensitive bool   `json:"case_insensitive"`
}

type grepGlobFilter struct {
	pattern  string
	baseOnly bool
}

// matches accepts every file when no glob was supplied.
func (f *grepGlobFilter) matches(relativePath string) bool {
	if f == nil {
		return true
	}
	if f.baseOnly {
		relativePath = path.Base(relativePath)
	}
	return doublestar.MatchUnvalidated(f.pattern, relativePath)
}

// GrepTool searches workspace files with RE2, optionally using ripgrep to list files.
type GrepTool struct {
	workspace   *workspaces.Workspace
	ripgrepPath string
}

var _ tools.Tool = (*GrepTool)(nil)

// NewGrepTool requires a workspace and accepts an optional absolute path to ripgrep.
func NewGrepTool(workspace *workspaces.Workspace, ripgrepPath string) (*GrepTool, error) {
	if workspace == nil {
		return nil, errors.New("builtin: workspace is required")
	}
	return &GrepTool{
		workspace:   workspace,
		ripgrepPath: strings.TrimSpace(ripgrepPath),
	}, nil
}

// Definition describes grep to the caller.
func (g *GrepTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "grep",
		Description: "Search UTF-8 text in a workspace file or directory with an RE2 regular expression. " +
			"Supports an optional glob filter and case_insensitive matching. " +
			"Directory searches use ripgrep when available (respecting .gitignore) and fall back to a built-in walker without .gitignore support. " +
			"Skips .git and node_modules (unless selected as path), binary files, and files over 4 MiB. " +
			"Returns up to 100 matches or 50 KiB in relpath:line:text format, truncating lines over 300 characters.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string",
      "description": "Non-empty RE2 regular expression to match within each line."
    },
    "path": {
      "type": "string",
      "description": "File or directory inside the workspace. Defaults to the workspace root."
    },
    "glob": {
      "type": "string",
      "description": "Filter filenames (e.g. *.go) or use path separators to match paths relative to the search directory (e.g. pkg/**/*.go). For a single file, paths are workspace-relative."
    },
    "case_insensitive": {
      "type": "boolean",
      "description": "Ignore letter case when matching pattern. Defaults to false."
    }
  },
  "required": ["pattern"],
  "additionalProperties": false
}`),
	}
}

// Execute returns each matching line with its workspace path and line number.
func (g *GrepTool) Execute(ctx context.Context, args json.RawMessage) (result tools.Result, err error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	// Cancellation also wins when argument or path validation returns early.
	defer func() {
		if ctxErr := ctx.Err(); ctxErr != nil {
			result, err = tools.Result{}, ctxErr
		}
	}()

	input, err := tools.DecodeArgs[grepArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	if strings.TrimSpace(input.Pattern) == "" {
		return tools.ErrorResult("pattern must not be empty"), nil
	}
	expression := input.Pattern
	if input.CaseInsensitive {
		expression = "(?i)" + expression
	}
	matcher, err := regexp.Compile(expression)
	if err != nil {
		return tools.ErrorResult("invalid regex pattern %q: %v", input.Pattern, err), nil
	}

	var filter *grepGlobFilter
	if trimmedGlob := strings.TrimSpace(input.Glob); trimmedGlob != "" {
		pattern, err := normalizeGlobPattern(trimmedGlob)
		if err != nil {
			return tools.ErrorResult("%v", err), nil
		}
		// Normalization removes "./", but "./*.go" must still match only the search root.
		filter = &grepGlobFilter{
			pattern:  pattern,
			baseOnly: !strings.ContainsAny(trimmedGlob, `/\`),
		}
	}

	searchTarget := g.workspace.Root()
	trimmedPath := strings.TrimSpace(input.Path)
	searchLabel := cmp.Or(trimmedPath, ".")
	if trimmedPath != "" {
		searchTarget, err = g.workspace.ResolvePath(input.Path)
		if err != nil {
			return tools.ErrorResult("%v", err), nil
		}
	}
	info, err := os.Stat(searchTarget)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tools.ErrorResult("path %q does not exist", searchLabel), nil
		}
		return tools.ErrorResult("stat %q: %v", searchLabel, err), nil
	}

	collector := &grepCollector{
		matcher: matcher,
	}
	var scanErr error
	if info.IsDir() {
		ripgrepResults, usedRipgrep := g.searchWithRipgrep(
			ctx,
			searchTarget,
			filter,
			matcher,
		)
		if usedRipgrep {
			collector = ripgrepResults
		} else if ctx.Err() == nil {
			scanErr = g.walkGrepMatches(ctx, searchTarget, filter, collector)
		}
	} else {
		// Opening a FIFO may block indefinitely while waiting for a writer.
		if !info.Mode().IsRegular() {
			return tools.ErrorResult("path %q is not a regular file or directory", searchLabel), nil
		}
		// Use the resolved target for I/O and the requested file name for glob and output.
		displayPath, err := g.singleFileDisplayPath(input.Path, searchTarget)
		if err != nil {
			return tools.ErrorResult("%v", err), nil
		}
		if filter.matches(displayPath) {
			scanErr = collector.scanFile(ctx, searchTarget, displayPath)
		}
	}

	if scanErr != nil && !errors.Is(scanErr, errGrepLimitReached) {
		if info.IsDir() {
			return tools.ErrorResult("walk %q: %v", searchLabel, scanErr), nil
		}
		return tools.ErrorResult("read %q: %v", searchLabel, scanErr), nil
	}
	if len(collector.lines) == 0 {
		return tools.TextResult("(no matches found)"), nil
	}
	output := strings.Join(collector.lines, "\n")
	if collector.truncated {
		output += "\n[Truncated at output limit; narrow pattern, path, or glob filter.]"
	}
	return tools.TextResult(output), nil
}

// singleFileDisplayPath resolves parent links but keeps the file name used for filtering and display.
func (g *GrepTool) singleFileDisplayPath(rawPath, searchTarget string) (string, error) {
	for len(rawPath) > 0 && os.IsPathSeparator(rawPath[len(rawPath)-1]) {
		rawPath = rawPath[:len(rawPath)-1]
	}
	// Split without cleaning ".." before the workspace resolves directory links.
	parent, name := filepath.Split(rawPath)
	if name == "" || name == "." || name == ".." {
		return g.workspace.RelPath(searchTarget)
	}
	directory, err := g.workspace.ResolvePath(cmp.Or(parent, "."))
	if err != nil {
		return g.workspace.RelPath(searchTarget)
	}
	return g.workspace.RelPath(filepath.Join(directory, name))
}

// walkGrepMatches scans in WalkDir order and stops as soon as a match exceeds the budget.
func (g *GrepTool) walkGrepMatches(
	ctx context.Context,
	searchTarget string,
	filter *grepGlobFilter,
	collector *grepCollector,
) error {
	return filepath.WalkDir(searchTarget, func(current string, entry fs.DirEntry, entryErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entryErr != nil {
			// An unreadable root fails the request. Skip inaccessible children.
			if current == searchTarget {
				return entryErr
			}
			return nil
		}
		if entry.IsDir() {
			if current != searchTarget && shouldSkipDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}

		// Only a glob needs a search-relative path. Output is always workspace-relative.
		if filter != nil {
			relativeToSearch, err := filepath.Rel(searchTarget, current)
			if err != nil || !filter.matches(filepath.ToSlash(relativeToSearch)) {
				return nil
			}
		}
		target, ok := g.resolveScannableFile(current, entry)
		if !ok {
			return nil
		}
		displayPath, err := g.workspace.RelPath(current)
		if err != nil {
			return nil
		}
		err = collector.scanFile(ctx, target, displayPath)
		if errors.Is(err, errGrepLimitReached) {
			return err
		}
		// A file may disappear or become unreadable after the directory listing.
		return ctx.Err()
	})
}

// resolveScannableFile follows file links only when their targets stay inside the workspace.
func (g *GrepTool) resolveScannableFile(current string, entry fs.DirEntry) (string, bool) {
	if entry.Type()&fs.ModeSymlink != 0 {
		target, err := g.workspace.ResolvePath(current)
		if err != nil {
			return "", false
		}
		info, err := os.Stat(target)
		return target, err == nil && info.Mode().IsRegular() && info.Size() <= maxGrepFileBytes
	}
	if !entry.Type().IsRegular() {
		return "", false
	}
	info, err := entry.Info()
	return current, err == nil && info.Mode().IsRegular() && info.Size() <= maxGrepFileBytes
}

// searchWithRipgrep reports whether the listing can be used, including an empty result.
func (g *GrepTool) searchWithRipgrep(
	ctx context.Context,
	searchTarget string,
	filter *grepGlobFilter,
	matcher *regexp.Regexp,
) (*grepCollector, bool) {
	// Never let os/exec look up a program name on PATH.
	if !filepath.IsAbs(g.ripgrepPath) {
		return nil, false
	}

	// Sort before applying the output limit. Positive globs would override ignore rules.
	command := exec.CommandContext(
		ctx,
		g.ripgrepPath,
		"--files",
		"--hidden",
		"--no-config",
		"--null",
		"--sort=path",
		"--glob=!.git",
		"--glob=!node_modules",
	)
	command.Dir = searchTarget
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false
	}
	if err := command.Start(); err != nil {
		return nil, false
	}

	// Keep partial matches out of the Go walk if ripgrep fails midway.
	collector := &grepCollector{matcher: matcher}
	scanErr := g.scanRipgrepFiles(
		ctx,
		bufio.NewReader(stdout),
		searchTarget,
		filter,
		collector,
	)

	// Stop the writer before waiting if we stopped reading its pipe early.
	if scanErr != nil {
		_ = command.Process.Kill()
	}
	waitErr := command.Wait()
	if errors.Is(scanErr, errGrepLimitReached) {
		return collector, true
	}
	if scanErr != nil || ctx.Err() != nil {
		return nil, false
	}
	if waitErr == nil {
		return collector, true
	}
	// Exit code 1 means no candidates. Retrying would bring back ignored files.
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
		return collector, true
	}
	return nil, false
}

// scanRipgrepFiles reads NUL-delimited paths and applies the same filter and scanner as the Go walk.
func (g *GrepTool) scanRipgrepFiles(
	ctx context.Context,
	reader *bufio.Reader,
	searchTarget string,
	filter *grepGlobFilter,
	collector *grepCollector,
) error {
	for {
		// CommandContext stops the child, but its pipe may still hold buffered paths.
		if err := ctx.Err(); err != nil {
			return err
		}
		record, err := reader.ReadString(0)
		// EOF is clean only between records. A partial path invalidates the listing.
		if errors.Is(err, io.EOF) && record == "" {
			return ctx.Err()
		}
		if err != nil {
			return err
		}

		name := strings.TrimSuffix(record, "\x00")
		slashPath := strings.TrimPrefix(filepath.ToSlash(name), "./")
		if slashPath == "" || !filter.matches(slashPath) {
			continue
		}
		target, displayPath, ok := g.resolveRipgrepFile(searchTarget, slashPath)
		if !ok {
			continue
		}
		// Skip files that disappeared or became unreadable after listing.
		err = collector.scanFile(ctx, target, displayPath)
		if errors.Is(err, errGrepLimitReached) {
			return err
		}
	}
}

// resolveRipgrepFile accepts only local paths to regular files within the size limit.
func (g *GrepTool) resolveRipgrepFile(searchTarget, slashPath string) (string, string, bool) {
	relativePath := filepath.FromSlash(slashPath)
	if !filepath.IsLocal(relativePath) {
		return "", "", false
	}
	fullPath := filepath.Join(searchTarget, relativePath)
	// Resolve links in both the file name and its parent directories before reading.
	target, err := g.workspace.ResolvePath(fullPath)
	if err != nil {
		return "", "", false
	}
	// Check before opening: a named pipe can block waiting for a writer.
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxGrepFileBytes {
		return "", "", false
	}
	displayPath, err := g.workspace.RelPath(fullPath)
	return target, displayPath, err == nil
}

type grepCollector struct {
	matcher   *regexp.Regexp
	lines     []string
	usedBytes int
	truncated bool
}

// scanFile streams one file and closes it before the walk advances to the next entry.
func (c *grepCollector) scanFile(ctx context.Context, filePath, displayPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	// Recheck the opened file and bound the read even if the file grows.
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxGrepFileBytes {
		return nil
	}

	// Peek leaves the first line intact, including in files shorter than the sample.
	reader := bufio.NewReader(io.LimitReader(file, maxGrepFileBytes))
	sample, err := reader.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if isBinarySample(sample) {
		return nil
	}

	for lineNumber := 1; ; lineNumber++ {
		line, hasLine, err := readGrepLine(ctx, reader)
		if err != nil || !hasLine {
			return err
		}
		// Match the entire line before shortening its display text.
		if !c.matcher.Match(line) {
			continue
		}

		snippet, trimmed := tools.TruncateLine(string(line), maxGrepLineRunes)
		if trimmed {
			snippet += "..."
		}
		entry := fmt.Sprintf("%s:%d:%s", displayPath, lineNumber, snippet)
		addBytes := len(entry)
		if len(c.lines) > 0 {
			addBytes++ // Include the newline between results.
		}
		// Only an additional match proves the results are incomplete.
		if len(c.lines) >= maxGrepMatches || (len(c.lines) > 0 && c.usedBytes+addBytes > maxGrepBytes) {
			c.truncated = true
			return errGrepLimitReached
		}
		c.lines = append(c.lines, entry)
		c.usedBytes += addBytes
	}
}

// readGrepLine removes LF or CRLF but preserves a lone CR at EOF.
func readGrepLine(ctx context.Context, reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		fragment, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, fragment...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		// Borrow the reader buffer for short lines. Only split lines need a copy.
		if len(line) == 0 {
			line = fragment
		} else {
			line = append(line, fragment...)
		}
		if errors.Is(err, io.EOF) {
			return line, len(line) > 0, nil
		}
		return bytes.TrimSuffix(line[:len(line)-1], []byte("\r")), true, nil
	}
}
