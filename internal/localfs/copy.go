package localfs

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type copyItem struct {
	source          string
	sourceLocation  string
	destination     string
	destinationReal string
	name            string
}

type copyPlan struct {
	items     []copyItem
	conflicts []string
}

// CopyPaths copies local files and directories into targetDir without removing
// the sources. When overwrite is false, an existing destination makes the
// operation return its conflicting names without copying anything; otherwise
// the full batch is copied. A caller can use that preflight result to request
// confirmation, then retry the same batch with overwrite true.
func CopyPaths(targetDir string, sourcePaths []string, overwrite bool) ([]string, error) {
	plan, err := prepareCopy(targetDir, sourcePaths)
	if err != nil {
		return nil, err
	}
	if !overwrite && len(plan.conflicts) > 0 {
		return plan.conflicts, nil
	}
	for _, item := range plan.items {
		if err := copyWithReplace(item.source, item.destination, overwrite); err != nil {
			return nil, fmt.Errorf("copy %q: %w", item.name, err)
		}
	}
	return nil, nil
}

func prepareCopy(targetDir string, sourcePaths []string) (copyPlan, error) {
	if strings.TrimSpace(targetDir) == "" {
		return copyPlan{}, fmt.Errorf("copy target directory is empty")
	}
	targetAbs, err := filepath.Abs(targetDir)
	if err != nil {
		return copyPlan{}, fmt.Errorf("resolve copy target: %w", err)
	}
	targetAbs = filepath.Clean(targetAbs)
	targetInfo, err := os.Stat(targetAbs)
	if err != nil {
		return copyPlan{}, fmt.Errorf("inspect copy target: %w", err)
	}
	if !targetInfo.IsDir() {
		return copyPlan{}, fmt.Errorf("copy target %q is not a directory", targetAbs)
	}
	targetReal, err := filepath.EvalSymlinks(targetAbs)
	if err != nil {
		return copyPlan{}, fmt.Errorf("resolve copy target: %w", err)
	}

	plan := copyPlan{}
	seenSources := make(map[string]bool, len(sourcePaths))
	seenDestinations := make(map[string]string, len(sourcePaths))
	for _, source := range sourcePaths {
		if source == "" {
			continue
		}
		sourceAbs, err := filepath.Abs(source)
		if err != nil {
			return copyPlan{}, fmt.Errorf("resolve source %q: %w", source, err)
		}
		sourceAbs = filepath.Clean(sourceAbs)
		sourceKey := copyPathKey(sourceAbs)
		if seenSources[sourceKey] {
			continue
		}
		seenSources[sourceKey] = true

		sourceInfo, err := os.Lstat(sourceAbs)
		if err != nil {
			return copyPlan{}, fmt.Errorf("inspect source %q: %w", sourceAbs, err)
		}
		name := filepath.Base(sourceAbs)
		if name == "." || name == string(filepath.Separator) || name == filepath.VolumeName(sourceAbs)+string(filepath.Separator) {
			return copyPlan{}, fmt.Errorf("cannot copy filesystem root %q", sourceAbs)
		}
		destination := filepath.Join(targetAbs, name)
		destinationReal := filepath.Join(targetReal, name)
		if previous, exists := seenDestinations[copyPathKey(destination)]; exists {
			return copyPlan{}, fmt.Errorf("sources %q and %q have the same destination name", previous, sourceAbs)
		}
		seenDestinations[copyPathKey(destination)] = sourceAbs

		sourceLocation, err := resolvedEntryPath(sourceAbs)
		if err != nil {
			return copyPlan{}, fmt.Errorf("resolve source location %q: %w", sourceAbs, err)
		}
		if sourceInfo.IsDir() {
			sourceReal, err := filepath.EvalSymlinks(sourceAbs)
			if err != nil {
				return copyPlan{}, fmt.Errorf("resolve source directory %q: %w", sourceAbs, err)
			}
			if pathWithin(sourceReal, targetReal) {
				return copyPlan{}, fmt.Errorf("cannot recursively copy directory %q into itself", sourceAbs)
			}
		}

		if destinationInfo, err := os.Lstat(destination); err == nil {
			if os.SameFile(sourceInfo, destinationInfo) {
				return copyPlan{}, fmt.Errorf("cannot copy %q onto itself", sourceAbs)
			}
			plan.conflicts = append(plan.conflicts, name)
		} else if !os.IsNotExist(err) {
			return copyPlan{}, fmt.Errorf("inspect destination %q: %w", destination, err)
		}
		plan.items = append(plan.items, copyItem{
			source: sourceAbs, sourceLocation: sourceLocation,
			destination: destination, destinationReal: destinationReal, name: name,
		})
	}
	if len(plan.items) == 0 {
		return copyPlan{}, fmt.Errorf("no local paths to copy")
	}
	for _, destination := range plan.items {
		for _, source := range plan.items {
			if pathWithin(destination.destination, source.source) ||
				pathWithin(destination.destination, source.sourceLocation) ||
				pathWithin(destination.destinationReal, source.source) ||
				pathWithin(destination.destinationReal, source.sourceLocation) {
				return copyPlan{}, fmt.Errorf("destination %q would replace source %q", destination.destination, source.source)
			}
		}
	}
	return plan, nil
}

func copyPathKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func resolvedEntryPath(path string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func pathWithin(base, candidate string) bool {
	if runtime.GOOS == "windows" {
		base = strings.ToLower(base)
		candidate = strings.ToLower(candidate)
	}
	rel, err := filepath.Rel(base, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func copyWithReplace(source, destination string, overwrite bool) error {
	return copyWithReplaceUsing(source, destination, overwrite, os.Rename)
}

func copyWithReplaceUsing(source, destination string, overwrite bool, rename func(string, string) error) error {
	parent := filepath.Dir(destination)
	stageDir, err := os.MkdirTemp(parent, ".vela-copy-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	removeStage := true
	defer func() {
		if removeStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	newDir := filepath.Join(stageDir, "new")
	backupDir := filepath.Join(stageDir, "old")
	if err := os.Mkdir(newDir, 0o700); err != nil {
		return fmt.Errorf("prepare new item staging: %w", err)
	}
	if err := os.Mkdir(backupDir, 0o700); err != nil {
		return fmt.Errorf("prepare backup staging: %w", err)
	}
	staged := filepath.Join(newDir, filepath.Base(destination))
	if err := copyNode(source, staged); err != nil {
		return fmt.Errorf("stage source: %w", err)
	}

	backup := filepath.Join(backupDir, filepath.Base(destination))
	_, statErr := os.Lstat(destination)
	movedOld := false
	switch {
	case statErr == nil:
		if !overwrite {
			return fmt.Errorf("destination appeared after conflict check")
		}
		if err := rename(destination, backup); err != nil {
			return fmt.Errorf("stage existing destination: %w", err)
		}
		movedOld = true
	case !os.IsNotExist(statErr):
		return fmt.Errorf("inspect destination: %w", statErr)
	}

	if err := rename(staged, destination); err != nil {
		if movedOld {
			if restoreErr := rename(backup, destination); restoreErr != nil {
				removeStage = false
				return fmt.Errorf("install copied item: %w; restore previous destination %q failed; backup retained at %q: %w",
					err, destination, backup, restoreErr)
			}
		}
		return fmt.Errorf("install copied item: %w", err)
	}
	return nil
}

func copyNode(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(link, destination)
	}
	if info.IsDir() {
		if err := os.Mkdir(destination, mode.Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyNode(filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Chmod(destination, mode.Perm()); err != nil {
			return err
		}
		return os.Chtimes(destination, info.ModTime(), info.ModTime())
	}
	if !mode.IsRegular() {
		return fmt.Errorf("unsupported source file type %q", source)
	}

	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if err := os.Chmod(destination, mode.Perm()); err != nil {
		return err
	}
	return os.Chtimes(destination, info.ModTime(), info.ModTime())
}
