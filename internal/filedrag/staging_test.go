package filedrag

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStageDirUsesApplicationDataWhenSystemTempIsUnavailable(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(key, blocked)
	}
	if dir, err := StageDir(); err == nil {
		DiscardStaged(dir, 0)
		t.Fatal("legacy staging unexpectedly succeeded with unavailable TEMP")
	}
	dataDir := filepath.Join(root, "app-data")
	dir, err := StageDir(dataDir)
	if err != nil {
		t.Fatalf("app data staging should not use TEMP: %v", err)
	}
	if filepath.Dir(dir) != filepath.Join(dataDir, stageRootName) || !isStageDir(dir) {
		t.Fatalf("unexpected staging location %q", dir)
	}
	file := filepath.Join(dir, "download.txt")
	if err := os.WriteFile(file, []byte("downloaded bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	DiscardStaged(dir, 0)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("staging directory was not removed: %v", err)
	}
	unrelated := filepath.Join(dataDir, stagePrefix+"user-folder")
	if err := os.MkdirAll(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	DiscardStaged(unrelated, 0)
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated directory must be preserved: %v", err)
	}
}

func TestCleanStagedKeepsRecentAndUnrelatedApplicationData(t *testing.T) {
	dataDir := t.TempDir()
	legacy := filepath.Join(dataDir, "legacy-temp")
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(key, legacy)
	}
	old, err := StageDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	recent, err := StageDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-staleStageAge - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dataDir, stageRootName, "keep-me")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	CleanStaged(dataDir)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old stage must be removed: %v", err)
	}
	for _, path := range []string{recent, other} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("recent/unrelated path must be kept %q: %v", path, err)
		}
	}
}
