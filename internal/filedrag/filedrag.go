// Package filedrag carries file drags between the application window and
// other programs: files dropped onto the window, and files dragged from
// it. go-gui offers neither on Windows, which is where they are needed.
package filedrag

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Effect is what the target did with the dragged files.
type Effect uint32

// Drop effects as Windows reports them.
const (
	EffectNone Effect = 0
	EffectCopy Effect = 1
	EffectMove Effect = 2
	EffectLink Effect = 4
)

// ErrUnsupported is returned on systems without a file drag.
var ErrUnsupported = errors.New("system file drag is not supported")

const (
	stagePrefix   = "vela-drag-"
	stageRootName = ".vela-drag-cache"
	staleStageAge = 7 * 24 * time.Hour
)

// StageDir keeps remote-drag staging beside the application's writable data,
// rather than depending on permission to create directories in Windows TEMP.
// The no-argument form retains support for legacy temporary staging.
func StageDir(userDataDir ...string) (string, error) {
	root := stageRoot(userDataDir)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, stagePrefix+"*")
}

func stageRoot(userDataDir []string) string {
	if len(userDataDir) > 0 && userDataDir[0] != "" {
		return filepath.Join(userDataDir[0], stageRootName)
	}
	return os.TempDir()
}

// DiscardStaged removes a staging dir. A drag that came to nothing leaves
// nobody reading the files, so it goes at once. A completed drop leaves
// the target program time to copy the files; locked paths are retried and
// any crash leftovers are swept after they have been stale for a week.
func DiscardStaged(dir string, delay time.Duration) {
	if !isStageDir(dir) {
		return
	}
	remove := func() { removeStaged(dir, 0) }
	if delay <= 0 {
		remove()
		return
	}
	time.AfterFunc(delay, remove)
}

func removeStaged(dir string, attempt int) {
	err := os.RemoveAll(dir)
	if err == nil || errors.Is(err, os.ErrNotExist) || attempt >= 120 {
		return
	}
	time.AfterFunc(30*time.Second, func() { removeStaged(dir, attempt+1) })
}

func isStageDir(dir string) bool {
	if dir == "" || !strings.HasPrefix(filepath.Base(filepath.Clean(dir)), stagePrefix) {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return false
	}
	parent := filepath.Clean(filepath.Dir(abs))
	tmp = filepath.Clean(tmp)
	return parent == tmp || strings.EqualFold(parent, tmp) || filepath.Base(parent) == stageRootName
}

// CleanStaged removes old application-owned staging, including legacy TEMP
// locations. Recent directories may belong to another active Vela process.
func CleanStaged(userDataDir ...string) {
	cleanStagedRoot(os.TempDir())
	if len(userDataDir) > 0 && userDataDir[0] != "" {
		cleanStagedRoot(stageRoot(userDataDir))
	}
}

func cleanStagedRoot(tmp string) {
	items, err := os.ReadDir(tmp)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-staleStageAge)
	for _, it := range items {
		if !it.IsDir() || !strings.HasPrefix(it.Name(), stagePrefix) {
			continue
		}
		info, err := it.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(tmp, it.Name()))
	}
}
