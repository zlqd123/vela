package localfs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestCopyPathsCopiesFilesAndDirectoriesWithoutRemovingSources(t *testing.T) {
	root := t.TempDir()
	sources := filepath.Join(root, "sources")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(sources, "folder", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sources, "notes.txt")
	if err := os.WriteFile(file, []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(sources, "folder", "nested", "data.txt")
	if err := os.WriteFile(nested, []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}

	conflicts, err := CopyPaths(target, []string{file, filepath.Join(sources, "folder")}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", conflicts)
	}
	for _, check := range []struct{ path, want string }{
		{filepath.Join(target, "notes.txt"), "notes"},
		{filepath.Join(target, "folder", "nested", "data.txt"), "nested"},
		{file, "notes"},
		{nested, "nested"},
	} {
		got, err := os.ReadFile(check.path)
		if err != nil {
			t.Fatalf("read %s: %v", check.path, err)
		}
		if string(got) != check.want {
			t.Errorf("%s = %q, want %q", check.path, got, check.want)
		}
	}
}

func TestCopyPathsConfirmsOverwriteForWholeBatch(t *testing.T) {
	root := t.TempDir()
	sourceDir := filepath.Join(root, "source")
	targetDir := filepath.Join(root, "target")
	if err := os.Mkdir(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sourceDir, "report.txt")
	destination := filepath.Join(targetDir, "report.txt")
	if err := os.WriteFile(source, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	conflicts, err := CopyPaths(targetDir, []string{source}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 1 || conflicts[0] != "report.txt" {
		t.Fatalf("conflicts = %v, want [report.txt]", conflicts)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "old" {
		t.Fatalf("preflight changed existing destination: content=%q err=%v", got, err)
	}

	if conflicts, err = CopyPaths(targetDir, []string{source}, true); err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("overwrite returned conflicts: %v", conflicts)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "new" {
		t.Fatalf("overwritten destination = %q err=%v, want new", got, err)
	}
	if got, err := os.ReadFile(source); err != nil || string(got) != "new" {
		t.Fatalf("source was not preserved: content=%q err=%v", got, err)
	}
}

func TestCopyPathsRejectsSelfAndRecursiveCopies(t *testing.T) {
	t.Run("self", func(t *testing.T) {
		target := t.TempDir()
		source := filepath.Join(target, "same.txt")
		if err := os.WriteFile(source, []byte("same"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := CopyPaths(target, []string{source}, false); err == nil {
			t.Fatal("copying a file onto itself was accepted")
		}
	})

	t.Run("recursive directory", func(t *testing.T) {
		root := t.TempDir()
		source := filepath.Join(root, "tree")
		target := filepath.Join(source, "nested-target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := CopyPaths(target, []string{source}, false); err == nil {
			t.Fatal("copying a directory into itself was accepted")
		}
	})
}

func TestCopyPathsRejectsDuplicateDestinationNames(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	sources := []string{filepath.Join(root, "a"), filepath.Join(root, "b")}
	for _, dir := range sources {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte(dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{filepath.Join(sources[0], "same.txt"), filepath.Join(sources[1], "same.txt")}
	if _, err := CopyPaths(target, paths, false); err == nil {
		t.Fatal("sources with the same destination name were accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "same.txt")); !os.IsNotExist(err) {
		t.Fatalf("copy partially wrote duplicate destination: %v", err)
	}
}

func TestCopyPathsRejectsDuplicateDirectoryNames(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	first := filepath.Join(root, "a", "folder")
	second := filepath.Join(root, "b", "folder")
	for _, dir := range []string{target, first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "item.txt"), []byte(dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CopyPaths(target, []string{first, second}, false); err == nil {
		t.Fatal("directories with the same destination name were accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "folder")); !os.IsNotExist(err) {
		t.Fatalf("duplicate directory copy wrote a destination: %v", err)
	}
}

func TestCopyPathsPreservesDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	realDir := filepath.Join(root, "real-dir")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(realDir, "inside.txt")
	if err := os.WriteFile(inside, []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked-dir")
	if err := os.Symlink(realDir, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlink requires privilege:", err)
		}
		t.Fatal(err)
	}

	if conflicts, err := CopyPaths(target, []string{link}, false); err != nil || len(conflicts) != 0 {
		t.Fatalf("copy symlink: conflicts=%v err=%v", conflicts, err)
	}
	copiedLink := filepath.Join(target, "linked-dir")
	info, err := os.Lstat(copiedLink)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("copied item mode = %v, want symlink", info.Mode())
	}
	if got, err := os.Readlink(copiedLink); err != nil || got != realDir {
		t.Fatalf("copied symlink target = %q err=%v, want %q", got, err, realDir)
	}
	if got, err := os.ReadFile(inside); err != nil || string(got) != "inside" {
		t.Fatalf("symlink target content changed: %q err=%v", got, err)
	}
}

func TestCopyPathsKeepsDestinationInsideTargetWithParentSegments(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "outside") + string(filepath.Separator) + ".." + string(filepath.Separator) + "payload.txt"
	cleanSource := filepath.Join(root, "payload.txt")
	if err := os.WriteFile(cleanSource, []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if conflicts, err := CopyPaths(target, []string{source}, false); err != nil || len(conflicts) != 0 {
		t.Fatalf("copy normalized source path: conflicts=%v err=%v", conflicts, err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "payload.txt")); err != nil || string(got) != "safe" {
		t.Fatalf("target copy = %q err=%v", got, err)
	}
	if got, err := os.ReadFile(cleanSource); err != nil || string(got) != "safe" {
		t.Fatalf("source outside target changed: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "outside", "payload.txt")); !os.IsNotExist(err) {
		t.Fatalf("parent segments created an escaped path: %v", err)
	}
}

func TestCopyPathsRejectsDestinationAncestorOfAnySource(t *testing.T) {
	target := t.TempDir()
	source := filepath.Join(target, "foo", "sub", "foo")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("must survive"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := CopyPaths(target, []string{source}, true); err == nil {
		t.Fatal("destination ancestor of the source was accepted")
	}
	if got, err := os.ReadFile(source); err != nil || string(got) != "must survive" {
		t.Fatalf("source under destination ancestor changed: %q err=%v", got, err)
	}
}

func TestCopyWithReplaceRetainsBackupWhenRestoreFails(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.txt")
	destination := filepath.Join(root, "target", "item.txt")
	if err := os.Mkdir(filepath.Dir(destination), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	installErr := errors.New("install failed")
	restoreErr := errors.New("restore failed")
	calls := 0
	var backup string
	rename := func(oldPath, newPath string) error {
		calls++
		switch calls {
		case 1:
			backup = newPath
			return os.Rename(oldPath, newPath)
		case 2:
			return installErr
		case 3:
			return restoreErr
		default:
			return errors.New("unexpected rename call")
		}
	}

	err := copyWithReplaceUsing(source, destination, true, rename)
	if err == nil {
		t.Fatal("expected install and restore errors")
	}
	if !errors.Is(err, installErr) || !errors.Is(err, restoreErr) {
		t.Fatalf("error does not preserve both causes: %v", err)
	}
	if backup == "" || !strings.Contains(err.Error(), strconv.Quote(backup)) {
		t.Fatalf("error does not report retained backup path %q: %v", backup, err)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("backup missing after restore failure: %v", err)
	}
	if got, err := os.ReadFile(backup); err != nil || string(got) != "old" {
		t.Fatalf("retained backup = %q, err=%v; want old contents", got, err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("destination unexpectedly exists after failed install/restore: %v", err)
	}
}

func TestCopyPathsRejectsBatchDestinationOverwritingAnotherSource(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	sourceA := filepath.Join(root, "from-a", "parent")
	sourceB := filepath.Join(target, "parent", "sub", "child.txt")
	if err := os.MkdirAll(filepath.Dir(sourceA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sourceB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourceA, []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourceB, []byte("B"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := CopyPaths(target, []string{sourceA, sourceB}, true); err == nil {
		t.Fatal("batch destination overwriting another source was accepted")
	}
	for _, check := range []struct{ path, want string }{{sourceA, "A"}, {sourceB, "B"}} {
		if got, err := os.ReadFile(check.path); err != nil || string(got) != check.want {
			t.Fatalf("source %s changed: %q err=%v", check.path, got, err)
		}
	}
}
