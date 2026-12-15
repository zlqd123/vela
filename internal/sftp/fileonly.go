package sftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/utils"
)

// pasteRemoteSFTP uses the same operation slot and cancellation as remote exec.
// A batch commits one source at a time, just like the SSH copy/move commands.
func (m *Manager) pasteRemoteSFTP(sessionID string, client remotefs.Client, sources []string, destination string, move bool) error {
	_, err := m.runRemoteOp(sessionID, func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := validateRemotePaste(client, sources, destination, true); err != nil {
			return "", err
		}
		info, err := client.Stat(destination)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("paste destination is not a directory")
		}
		for _, source := range sources {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if err := m.pasteSFTPEntry(ctx, client, source, pasteDest(destination, source), move); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if err != nil {
		m.logger.Debug("SFTP protocol paste failed", zap.String("sessionID", sessionID), zap.Bool("move", move), zap.Error(err))
	}
	return err
}

func (m *Manager) pasteSFTPEntry(ctx context.Context, client remotefs.Client, source, destination string, move bool) error {
	info, err := client.Lstat(source)
	if err != nil {
		return err
	}
	stageDir := path.Join(path.Dir(destination), ".vela-paste-"+utils.GenerateRandomID())
	if err := client.Mkdir(stageDir); err != nil {
		return err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			if err := removeSFTPPasteTree(client, stageDir); err != nil {
				m.logger.Warn("SFTP paste staging cleanup failed", zap.String("path", stageDir), zap.Error(err))
			}
		}
	}()
	if remotefs.Features(client).Permissions {
		if err := client.Chmod(stageDir, 0700); err != nil {
			return err
		}
	}
	staged := source
	if !move {
		staged = path.Join(stageDir, "incoming")
		dirModes := make(map[string]os.FileMode)
		// Copy merges directories. Clone the old destination into staging before
		// overlaying the source, so interruption cannot truncate existing files.
		if old, err := client.Lstat(destination); err == nil {
			if info.IsDir() && old.IsDir() {
				if err := copySFTPPasteTree(ctx, client, destination, staged, dirModes); err != nil {
					return err
				}
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := copySFTPPasteTree(ctx, client, source, staged, dirModes); err != nil {
			return err
		}
		if err := restoreSFTPPasteDirModes(ctx, client, dirModes); err != nil {
			return err
		}
	}
	keepStage, err = installSFTPPaste(ctx, client, staged, destination, stageDir)
	return err
}

// copySFTPPasteTree only writes inside a private staging directory. Lstat and
// ReadLink preserve symbolic links themselves, including dangling links.
func copySFTPPasteTree(ctx context.Context, client remotefs.Client, source, destination string, dirModes map[string]os.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := client.Lstat(source)
	if err != nil {
		return err
	}
	old, statErr := client.Lstat(destination)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	if statErr == nil && (!info.IsDir() || !old.IsDir()) {
		if err := removeSFTPPasteTree(client, destination); err != nil {
			return err
		}
		old = nil
		for name := range dirModes {
			if name == destination || strings.HasPrefix(name, destination+"/") {
				delete(dirModes, name)
			}
		}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if !remotefs.Features(client).Symlinks {
			return remotefs.ErrUnsupported
		}
		target, err := client.ReadLink(source)
		if err != nil {
			return err
		}
		return client.Symlink(target, destination)
	}
	if info.IsDir() {
		if old == nil {
			if err := client.Mkdir(destination); err != nil {
				return err
			}
		}
		// Keep cloned directories private and writable until the source overlay
		// finishes; read-only modes are restored deepest-first before commit.
		if remotefs.Features(client).Permissions {
			if err := client.Chmod(destination, 0700); err != nil {
				return err
			}
			dirModes[destination] = unixToFileMode(fileModeToUnix(info.Mode()))
		}
		entries, err := client.ReadDirContext(ctx, source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copySFTPPasteTree(ctx, client, path.Join(source, entry.Name()), path.Join(destination, entry.Name()), dirModes); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot copy special file %s over SFTP", source)
	}
	reader, err := client.Open(source)
	if err != nil {
		return err
	}
	writer, err := client.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return errors.Join(err, reader.Close())
	}
	if remotefs.Features(client).Permissions {
		if err := client.Chmod(destination, 0600); err != nil {
			return errors.Join(err, writer.Close(), reader.Close())
		}
	}
	// Hide ReaderFrom to keep one bounded buffer and check cancellation between
	// reads rather than scheduling an entire file through concurrent writes.
	count, copyErr := io.CopyBuffer(struct{ io.Writer }{writer}, &clipboardContextReader{ctx: ctx, reader: reader}, make([]byte, 32*1024))
	if err := errors.Join(copyErr, writer.Close(), reader.Close(), ctx.Err()); err != nil {
		return err
	}
	if count != info.Size() {
		return fmt.Errorf("source changed while copying %s", source)
	}
	if remotefs.Features(client).Permissions {
		return client.Chmod(destination, unixToFileMode(fileModeToUnix(info.Mode())))
	}
	return nil
}

func restoreSFTPPasteDirModes(ctx context.Context, client remotefs.Client, modes map[string]os.FileMode) error {
	if !remotefs.Features(client).Permissions {
		return ctx.Err()
	}
	paths := make([]string, 0, len(modes))
	for name := range modes {
		paths = append(paths, name)
	}
	sort.Slice(paths, func(i, j int) bool { return len(paths[i]) > len(paths[j]) })
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := client.Chmod(name, modes[name]); err != nil {
			return err
		}
	}
	return nil
}

// installSFTPPaste replaces a whole entry, including nonempty directories.
// Rename failure restores the old target and leaves a cut source untouched.
// If restoration fails, keepStage protects the only backup from cleanup.
func installSFTPPaste(ctx context.Context, client remotefs.Client, staged, destination, stageDir string) (keepStage bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, err = client.Lstat(destination)
	if errors.Is(err, fs.ErrNotExist) {
		return false, client.Rename(staged, destination)
	}
	if err != nil {
		return false, err
	}
	backup := path.Join(stageDir, "previous")
	if err := client.Rename(destination, backup); err != nil {
		return false, err
	}
	err = ctx.Err()
	if err == nil {
		err = client.Rename(staged, destination)
	}
	if err != nil {
		if restore := client.Rename(backup, destination); restore != nil {
			return true, fmt.Errorf("commit failed: %w; restore failed: %w; previous data retained at %s", err, restore, backup)
		}
		return false, err
	}
	return false, removeSFTPPasteTree(client, backup)
}

// Cleanup and staging replacement must never traverse a symbolic link, even
// when it points to a directory outside staging.
func removeSFTPPasteTree(client remotefs.Client, name string) error {
	info, err := client.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return client.Remove(name)
	}
	// Final modes may make a private staging/backup directory read-only.
	if remotefs.Features(client).Permissions {
		if err := client.Chmod(name, 0700); err != nil {
			if removeErr := client.RemoveDirectory(name); removeErr != nil {
				return errors.Join(err, removeErr)
			}
			return nil
		}
	}
	entries, err := client.ReadDir(name)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := removeSFTPPasteTree(client, path.Join(name, entry.Name())); err != nil {
			return err
		}
	}
	return client.RemoveDirectory(name)
}
