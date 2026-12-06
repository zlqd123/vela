package localfs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PasteConflicts validates the complete batch before reporting collisions.
func PasteConflicts(targetDir string, paths []string) ([]string, error) {
	plan, err := prepareCopy(targetDir, paths)
	return plan.conflicts, err
}

// MovePaths stages complete copies before removing any source. A failed copy or
// an unconfirmed collision never consumes the source tree.
func MovePaths(targetDir string, paths []string, overwrite bool) ([]string, error) {
	return MovePathsContext(context.Background(), targetDir, paths, overwrite)
}

func MovePathsContext(ctx context.Context, targetDir string, paths []string, overwrite bool) ([]string, error) {
	plan, err := prepareCopy(targetDir, paths)
	if err != nil {
		return nil, err
	}
	if !overwrite && len(plan.conflicts) != 0 {
		return plan.conflicts, nil
	}
	digests := make([]string, len(plan.items))
	for i, item := range plan.items {
		digests[i], err = treeDigest(ctx, item.source)
		if err != nil {
			return nil, err
		}
	}
	for _, item := range plan.items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := copyWithReplace(item.source, item.destination, overwrite); err != nil {
			return nil, err
		}
	}
	for i, item := range plan.items {
		current, err := treeDigest(ctx, item.source)
		if err != nil {
			return nil, err
		}
		copied, err := treeDigest(ctx, item.destination)
		if err != nil {
			return nil, err
		}
		if current != digests[i] || copied != digests[i] {
			return nil, errors.New("source changed while moving; source kept")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, item := range plan.items {
		if err := os.RemoveAll(item.source); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// Content and tree verification avoids removing a source changed during copy.
func treeDigest(ctx context.Context, root string) (string, error) {
	hash := sha256.New()
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%q %v ", relative, info.Mode())
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(name)
			if err != nil {
				return err
			}
			fmt.Fprintf(hash, "%q", target)
		} else if info.Mode().IsRegular() {
			fmt.Fprintf(hash, "%d ", info.Size())
			file, err := os.Open(name)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(hash, file)
			if err := errors.Join(copyErr, file.Close()); err != nil {
				return err
			}
		}
		return nil
	})
	return fmt.Sprintf("%x", hash.Sum(nil)), err
}

// InstallStaged commits an already closed sibling staging entry with rollback.
// It never truncates the existing destination while a transfer is running.
func InstallStaged(staged, target string, overwrite bool) error {
	if copyPathKey(staged) == copyPathKey(target) {
		return errors.New("staging path equals destination")
	}
	_, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return os.Rename(staged, target)
	}
	if err != nil {
		return err
	}
	if !overwrite {
		return fmt.Errorf("%s: %w", target, os.ErrExist)
	}
	backup, err := os.MkdirTemp(filepath.Dir(target), ".vela-backup-*")
	if err != nil {
		return err
	}
	old := filepath.Join(backup, "old")
	if err := os.Rename(target, old); err != nil {
		_ = os.Remove(backup)
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		if restore := os.Rename(old, target); restore != nil {
			return fmt.Errorf("commit: %w; restore failed: %w; old data retained at %s", err, restore, old)
		}
		_ = os.Remove(backup)
		return err
	}
	return os.RemoveAll(backup)
}

func ValidName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00") && filepath.Base(name) == name && filepath.IsLocal(name)
}

func Create(dir, name string, directory bool) error {
	if !ValidName(name) {
		return errors.New("invalid filename")
	}
	target := filepath.Join(dir, name)
	if directory {
		return os.Mkdir(target, 0755)
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	return file.Close()
}

func Rename(source, name string) error {
	if !ValidName(name) {
		return errors.New("invalid filename")
	}
	target := filepath.Join(filepath.Dir(source), name)
	if copyPathKey(source) == copyPathKey(target) {
		return nil
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", target, os.ErrExist)
	}
	return os.Rename(source, target)
}

func Delete(paths []string) error {
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if filepath.Dir(absolute) == absolute {
			return errors.New("cannot delete filesystem root")
		}
		if err := os.RemoveAll(absolute); err != nil {
			return err
		}
	}
	return nil
}

func Chmod(paths []string, bits uint32) error {
	mode := os.FileMode(bits & 0777)
	if bits&04000 != 0 {
		mode |= os.ModeSetuid
	}
	if bits&02000 != 0 {
		mode |= os.ModeSetgid
	}
	if bits&01000 != 0 {
		mode |= os.ModeSticky
	}
	for _, path := range paths {
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	}
	return nil
}

func Chown(paths []string, uid, gid int) error {
	for _, path := range paths {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}
