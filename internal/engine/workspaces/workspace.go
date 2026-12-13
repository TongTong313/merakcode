package workspaces

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxSymlinkHops = 40

type fileSnapshot struct {
	size    int64
	modTime time.Time
}

// Workspace guards paths under one canonical root directory.
type Workspace struct {
	root      string
	mu        sync.RWMutex
	snapshots map[string]fileSnapshot
}

// New opens an existing workspace directory.
func New(root string) (*Workspace, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, fmt.Errorf("workspace root must not be empty")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace root %q is not a directory", root)
	}
	return &Workspace{
		root:      canonical,
		snapshots: make(map[string]fileSnapshot),
	}, nil
}

// Root returns the canonical absolute workspace directory.
func (w *Workspace) Root() string {
	return w.root
}

// ResolvePath returns the canonical path within the workspace, including missing descendants.
func (w *Workspace) ResolvePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("invalid workspace path %q", path)
	}
	if !filepath.IsAbs(path) {
		switch {
		case filepath.VolumeName(path) != "":
			return "", fmt.Errorf("drive-relative path %q is outside workspace root", path)
		case os.IsPathSeparator(path[0]):
			// A rooted Windows path inherits the workspace volume.
			path = filepath.VolumeName(w.root) + filepath.FromSlash(path)
		default:
			// Join would collapse ".." before resolving the directory it follows.
			path = w.root + string(filepath.Separator) + path
		}
	}
	resolved, err := resolveRealPath(path)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", path, err)
	}
	if _, err := w.RelPath(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// RelPath returns path relative to the workspace root using forward slashes,
// or an error if path lies outside the workspace.
func (w *Workspace) RelPath(path string) (string, error) {
	relative, err := filepath.Rel(w.root, path)
	if err != nil || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("path %q is outside workspace root", path)
	}
	return filepath.ToSlash(relative), nil
}

// resolveRealPath follows existing links and preserves the order of parent components
// even when the final file or a link target has yet to be created.
func resolveRealPath(target string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		return resolved, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	// EvalSymlinks stops at missing components. Continue the physical walk for new files.
	current, pending := splitAbsolutePath(target)
	hops := 0
	missingDepth := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			current = filepath.Dir(current)
			if missingDepth > 0 {
				missingDepth--
			}
			continue
		}

		candidate := filepath.Join(current, part)
		if missingDepth > 0 {
			current = candidate
			missingDepth++
			continue
		}
		info, err := os.Lstat(candidate)
		if errors.Is(err, fs.ErrNotExist) {
			// Preserve the on-disk spelling of the existing prefix for snapshot keys.
			parent, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			current = filepath.Join(parent, part)
			missingDepth = 1
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if len(pending) > 0 && !info.IsDir() {
				return "", fmt.Errorf("path %q is not a directory", candidate)
			}
			current = candidate
			continue
		}

		// Substitute the link target before processing the remaining input (including "..").
		hops++
		if hops > maxSymlinkHops {
			return "", fmt.Errorf("too many symbolic links")
		}
		destination, err := os.Readlink(candidate)
		if err != nil {
			return "", err
		}
		var parts []string
		switch {
		case filepath.IsAbs(destination):
			current, parts = splitAbsolutePath(destination)
		case os.IsPathSeparator(destination[0]):
			// A rooted link target inherits the volume containing the link.
			current, parts = splitAbsolutePath(filepath.VolumeName(current) + filepath.FromSlash(destination))
		default:
			parts = strings.Split(filepath.ToSlash(destination), "/")
		}
		pending = append(parts, pending...)
	}
	if missingDepth == 0 {
		return filepath.EvalSymlinks(current)
	}
	return current, nil
}

// splitAbsolutePath separates the filesystem root without cleaning away parent components.
func splitAbsolutePath(path string) (string, []string) {
	volume := filepath.VolumeName(path)
	return volume + string(filepath.Separator), strings.Split(filepath.ToSlash(path[len(volume):]), "/")
}

// CheckWritable permits creating a file, or overwriting one whose recorded snapshot still matches.
func (w *Workspace) CheckWritable(path string) error {
	return w.checkFile(path, true)
}

// CheckEditable requires an existing regular file whose recorded snapshot still matches.
func (w *Workspace) CheckEditable(path string) error {
	return w.checkFile(path, false)
}

// checkFile resolves the target independently before applying the snapshot rules.
func (w *Workspace) checkFile(path string, allowCreate bool) error {
	path, err := w.ResolvePath(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if allowCreate && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("path %q is not a regular file", path)
	}
	w.mu.RLock()
	snapshot, ok := w.snapshots[path]
	w.mu.RUnlock()
	if !ok {
		return fmt.Errorf("file %q must be read before modifying; call read first", path)
	}
	if snapshot.size != info.Size() || !snapshot.modTime.Equal(info.ModTime()) {
		return fmt.Errorf("file %q has changed on disk; call read again", path)
	}
	return nil
}

// RecordRead records file metadata after a successful read. A nil info requests a fresh stat.
func (w *Workspace) RecordRead(path string, info fs.FileInfo) {
	w.recordSnapshot(path, info)
}

// RecordWrite refreshes the snapshot after a successful write. A nil info requests a fresh stat.
func (w *Workspace) RecordWrite(path string, info fs.FileInfo) {
	w.recordSnapshot(path, info)
}

// recordSnapshot accepts a previously resolved path and skips registration if stat fails.
func (w *Workspace) recordSnapshot(path string, info fs.FileInfo) {
	if _, err := w.RelPath(path); err != nil {
		return
	}
	if info == nil {
		var err error
		info, err = os.Stat(path)
		if err != nil {
			return
		}
	}
	snapshot := fileSnapshot{
		size:    info.Size(),
		modTime: info.ModTime(),
	}
	w.mu.Lock()
	w.snapshots[filepath.Clean(path)] = snapshot
	w.mu.Unlock()
}
