package localfs

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMovePathsUnicodeDirectoryAndConflictSafety(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source", "资料")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(source, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "sub", "中文.txt")
	if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if conflicts, err := MovePaths(target, []string{source}, false); err != nil || len(conflicts) != 0 {
		t.Fatalf("move=%v %v", conflicts, err)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "资料", "sub", "中文.txt")); err != nil || string(data) != "data" {
		t.Fatalf("destination=%q %v", data, err)
	}
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "new"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if conflicts, err := MovePaths(target, []string{source}, false); err != nil || len(conflicts) != 1 {
		t.Fatalf("unconfirmed move=%v %v", conflicts, err)
	}
	if _, err := os.Stat(filepath.Join(source, "new")); err != nil {
		t.Fatal("conflict consumed source")
	}
	for _, dest := range []string{filepath.Dir(source), source} {
		if _, err := MovePaths(dest, []string{source}, true); err == nil {
			t.Errorf("unsafe destination %s accepted", dest)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := MovePathsContext(ctx, target, []string{source}, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	if _, err := os.Stat(filepath.Join(source, "new")); err != nil {
		t.Fatal("cancel consumed source")
	}
}

func TestLocalCreateRenameDeleteAndInstall(t *testing.T) {
	root := t.TempDir()
	if err := Create(root, "中文.txt", false); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "中文.txt")
	if err := os.WriteFile(file, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Create(root, "中文.txt", false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("exclusive create=%v", err)
	}
	if err := Rename(file, "renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := Create(root, "资料", true); err != nil {
		t.Fatal(err)
	}
	if err := Create(root, "../escape", false); err == nil {
		t.Fatal("unsafe filename accepted")
	}
	stage := filepath.Join(root, "stage")
	if err := os.WriteFile(stage, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "renamed.txt")
	if err := InstallStaged(stage, target, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("unconfirmed install=%v", err)
	}
	if err := InstallStaged(stage, target, true); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "new" {
		t.Fatalf("install=%q %v", data, err)
	}
	if err := Delete([]string{target, filepath.Join(root, "资料")}); err != nil {
		t.Fatal(err)
	}
}

func TestCompressExtractUnicodeArchive(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "资料")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "中文.txt"), []byte("unicode"), 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "copy.zip")
	if err := CompressZip(context.Background(), []string{source}, archive); err != nil {
		t.Fatal(err)
	}
	if err := ExtractArchive(context.Background(), archive); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "copy", "资料", "中文.txt")); err != nil || string(got) != "unicode" {
		t.Fatalf("archive contents=%q %v", got, err)
	}
	if err := CompressZip(context.Background(), []string{source}, archive); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite=%v", err)
	}
	if err := ExtractArchive(context.Background(), archive); !errors.Is(err, os.ErrExist) {
		t.Fatalf("extract overwrite=%v", err)
	}
	if err := CompressZip(context.Background(), []string{source}, filepath.Join(source, "inside.zip")); err == nil {
		t.Fatal("nested archive accepted")
	}
}

func TestExtractRejectsTraversalAndSymlink(t *testing.T) {
	for _, member := range []string{"../escape.txt", "/absolute.txt", `..\escape.txt`, "C:/escape.txt", "link"} {
		t.Run(member, func(t *testing.T) {
			root := t.TempDir()
			file, err := os.Create(filepath.Join(root, "unsafe.zip"))
			if err != nil {
				t.Fatal(err)
			}
			writer := zip.NewWriter(file)
			header := &zip.FileHeader{Name: member}
			if member == "link" {
				header.SetMode(os.ModeSymlink | 0777)
			}
			entry, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = entry.Write([]byte("../outside")); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(writer.Close(), file.Close()); err != nil {
				t.Fatal(err)
			}
			if err := ExtractArchive(context.Background(), filepath.Join(root, "unsafe.zip")); err == nil {
				t.Fatal("unsafe archive accepted")
			}
			if _, err := os.Stat(filepath.Join(root, "unsafe")); !os.IsNotExist(err) {
				t.Fatal("failed extraction installed destination")
			}
		})
	}
}

func TestExtractTarAndGzip(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(map[bool]string{false: "tar", true: "gzip"}[compressed], func(t *testing.T) {
			root := t.TempDir()
			name := "copy.tar"
			if compressed {
				name += ".gz"
			}
			file, err := os.Create(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			var writer *tar.Writer
			var gz *gzip.Writer
			if compressed {
				gz = gzip.NewWriter(file)
				writer = tar.NewWriter(gz)
			} else {
				writer = tar.NewWriter(file)
			}
			if err := writer.WriteHeader(&tar.Header{Name: "中文.txt", Mode: 0600, Size: 4}); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write([]byte("data")); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if gz != nil {
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if err := ExtractArchive(context.Background(), filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "copy", "中文.txt")); err != nil || string(data) != "data" {
				t.Fatalf("tar=%q %v", data, err)
			}
		})
	}
}
