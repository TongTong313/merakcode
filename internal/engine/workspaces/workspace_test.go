package workspaces_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestWorkspacePaths(t *testing.T) {
	workspace := newWorkspace(t)
	existing := filepath.Join(workspace.Root(), "note.txt")
	if err := os.WriteFile(existing, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"note.txt",
		existing,
		"new/deep/file.txt",
	} {
		resolved, err := workspace.ResolvePath(path)
		if err != nil {
			t.Fatal(err)
		}
		want := existing
		display := "note.txt"
		if path == "new/deep/file.txt" {
			want = filepath.Join(workspace.Root(), path)
			display = path
		}
		if resolved != want || !filepath.IsAbs(resolved) {
			t.Fatalf("ResolvePath(%q) = %q, want %q", path, resolved, want)
		}
		relative, err := workspace.RelPath(resolved)
		if err != nil || relative != display {
			t.Fatalf("RelPath(%q) = %q, %v; want %q", resolved, relative, err, display)
		}
	}
}

func TestNewRequiresExistingDirectory(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"",
		"   ",
		filepath.Join(root, "missing"),
		file,
	} {
		if _, err := workspaces.New(path); err == nil {
			t.Errorf("New(%q) accepted an invalid root", path)
		}
	}
}

func TestRejectInvalidPaths(t *testing.T) {
	workspace := newWorkspace(t)
	sibling := workspace.Root() + "-secret"
	paths := []string{
		"",
		"  ",
		"file\x00.txt",
		"../outside",
		"a/../../outside",
		sibling,
		filepath.Join(sibling, "new"),
	}
	if volume := filepath.VolumeName(workspace.Root()); volume != "" {
		drive := "X:"
		if volume == drive {
			drive = "Y:"
		}
		paths = append(paths, drive+string(filepath.Separator)+"outside")
		paths = append(paths, "C:escape.txt", filepath.FromSlash("/outside/new.txt"), "/outside/new.txt")
	}
	for _, path := range paths {
		if _, err := workspace.ResolvePath(path); err == nil {
			t.Errorf("ResolvePath(%q) succeeded", path)
		}
		if err := workspace.CheckWritable(path); err == nil {
			t.Errorf("CheckWritable(%q) succeeded", path)
		}
	}
	if _, err := workspace.RelPath(sibling); err == nil {
		t.Error("RelPath accepted sibling directory")
	}
}

func makeSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink permission unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestResolveSymlinkTargets(t *testing.T) {
	workspace := newWorkspace(t)
	root := workspace.Root()
	outside := t.TempDir()
	if runtime.GOOS == "windows" {
		target := strings.TrimPrefix(filepath.Join(outside, "missing.txt"), filepath.VolumeName(outside))
		link := filepath.Join(root, "rooted-link")
		makeSymlink(t, target, link)
		if _, err := workspace.ResolvePath(link); err == nil {
			t.Errorf("ResolvePath(%q) accepted external link target %q", link, target)
		}
		if err := workspace.CheckWritable(link); err == nil {
			t.Errorf("CheckWritable(%q) accepted external link target %q", link, target)
		}
	}
	makeSymlink(t, outside, filepath.Join(root, "outside"))
	makeSymlink(t, filepath.Join(outside, "missing"), filepath.Join(root, "dangling"))
	makeSymlink(t, "cycle-b", filepath.Join(root, "cycle-a"))
	makeSymlink(t, "cycle-a", filepath.Join(root, "cycle-b"))
	for _, path := range []string{
		"outside",
		"outside/new",
		"dangling",
		"cycle-a",
	} {
		if _, err := workspace.ResolvePath(path); err == nil {
			t.Errorf("ResolvePath(%q) accepted unsafe link", path)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "inside"), 0700); err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, "inside", filepath.Join(root, "live"))
	makeSymlink(t, "inside/missing", filepath.Join(root, "future"))
	for alias, target := range map[string]string{
		"live":     "inside",
		"live/new": "inside/new",
		"future":   "inside/missing",
	} {
		got, err := workspace.ResolvePath(alias)
		if err != nil || got != filepath.Join(root, target) {
			t.Errorf("ResolvePath(%q) = %q, %v; want %q", alias, got, err, filepath.Join(root, target))
		}
	}
}

func TestChecksDistinguishCreateFromEdit(t *testing.T) {
	workspace := newWorkspace(t)
	missing := filepath.Join(workspace.Root(), "new")
	if err := workspace.CheckWritable(missing); err != nil {
		t.Fatal(err)
	}
	if err := workspace.CheckEditable(missing); err == nil {
		t.Error("editing a missing file succeeded")
	}
	for _, path := range []string{
		workspace.Root(),
		t.TempDir(),
		filepath.Join(t.TempDir(), "new"),
	} {
		if err := workspace.CheckWritable(path); err == nil {
			t.Errorf("writing %q allowed", path)
		}
		if err := workspace.CheckEditable(path); err == nil {
			t.Errorf("editing %q allowed", path)
		}
	}
}

func checkExisting(t *testing.T, workspace *workspaces.Workspace, path, wantMessage string) {
	t.Helper()
	for name, check := range map[string]func(string) error{
		"write": workspace.CheckWritable,
		"edit":  workspace.CheckEditable,
	} {
		err := check(path)
		if wantMessage == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), wantMessage) {
			t.Errorf("%s error = %v, want %q", name, err, wantMessage)
		}
	}
}

func TestReadPermitsChangingExistingFile(t *testing.T) {
	workspace := newWorkspace(t)
	for _, name := range []string{
		"supplied-info",
		"lookup-info",
	} {
		path := filepath.Join(workspace.Root(), name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		checkExisting(t, workspace, path, "read first")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if name == "lookup-info" {
			info = nil
		}
		workspace.RecordRead(path, info)
		checkExisting(t, workspace, path, "")
	}
}

func TestSnapshotChecksSizeAndModificationTime(t *testing.T) {
	for _, change := range []string{
		"size",
		"modification time",
	} {
		t.Run(change, func(t *testing.T) {
			workspace := newWorkspace(t)
			path := filepath.Join(workspace.Root(), "note")
			if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			workspace.RecordRead(path, info)
			content, stamp := "longer", info.ModTime()
			if change == "modification time" {
				content, stamp = "other", stamp.Add(time.Hour)
			}
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			checkExisting(t, workspace, path, "read again")
		})
	}
}

func TestRecordWriteRefreshesSnapshot(t *testing.T) {
	workspace := newWorkspace(t)
	path := filepath.Join(workspace.Root(), "note")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	workspace.RecordRead(path, nil)
	if err := os.WriteFile(path, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	checkExisting(t, workspace, path, "read again")
	workspace.RecordWrite(path, nil)
	checkExisting(t, workspace, path, "")
}

func TestConcurrentSnapshotAccess(t *testing.T) {
	workspace := newWorkspace(t)
	path := filepath.Join(workspace.Root(), "note")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		workers.Go(func() {
			<-start
			for range 50 {
				workspace.RecordRead(path, info)
				workspace.RecordWrite(path, info)
				if err := workspace.CheckWritable(path); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
}

func TestChecksResolveLinksWithoutPriorResolvePath(t *testing.T) {
	workspace := newWorkspace(t)
	outside := t.TempDir()
	alias := filepath.Join(workspace.Root(), "alias")
	makeSymlink(t, outside, alias)
	existing := filepath.Join(outside, "existing")
	if err := os.WriteFile(existing, nil, 0600); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(alias, "existing")
	missing := filepath.Join(workspace.Root(), "dangling")
	makeSymlink(t, filepath.Join(outside, "missing"), missing)
	for _, path := range []string{
		live,
		missing,
		filepath.Join(alias, "new"),
	} {
		checkExisting(t, workspace, path, "outside workspace")
	}
}

func TestParentOfLinkedDirectoryUsesRealParent(t *testing.T) {
	workspace := newWorkspace(t)
	target := filepath.Join(workspace.Root(), "nested", "child")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, target, filepath.Join(workspace.Root(), "alias"))
	// Keep the parent component so the filesystem can interpret it after following the link.
	input := filepath.FromSlash("alias/../new.txt")
	makeSymlink(t, input, filepath.Join(workspace.Root(), "future-note"))
	for _, path := range []string{
		input,
		"future-note",
	} {
		got, err := workspace.ResolvePath(path)
		want := filepath.Join(workspace.Root(), "nested", "new.txt")
		if err != nil || got != want {
			t.Errorf("ResolvePath(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
}

func TestChecksUsePhysicalParent(t *testing.T) {
	workspace := newWorkspace(t)
	outside := t.TempDir()
	child := filepath.Join(outside, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, child, filepath.Join(workspace.Root(), "outside_link"))
	raw := filepath.FromSlash("outside_link/../secret.txt")
	if _, err := workspace.ResolvePath(raw); err == nil {
		t.Error("resolved external parent")
	}
	checkExisting(t, workspace, raw, "outside workspace")
}

func TestCreatedFileKeepsRecordedPath(t *testing.T) {
	workspace := newWorkspace(t)
	directory := filepath.Join(workspace.Root(), "Notes")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workspace.Root(), "notes")); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	path, err := workspace.ResolvePath("notes/new.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace.RecordWrite(path, nil)
	checkExisting(t, workspace, path, "")
}
