package sftp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/transfer"
	"github.com/ilaziness/vela/internal/usererr"
	"github.com/ilaziness/vela/internal/utils"
)

// ClipboardTransfer describes one cross-pane batch, not a queued success.
// This backend returns only after every tracker and destination commit finishes.
type ClipboardTransfer struct {
	Paths       []string
	Destination string
	FromRemote  bool
	Move        bool
	Overwrite   bool
}

type clipboardNode struct {
	Rel  string
	Size int64
	Mode os.FileMode
	Mod  string
	Hash string
}
type clipboardTree struct {
	Source, Name string
	Nodes        []clipboardNode
	Size         int64
}

// ClipboardConflicts checks destination collisions without writing either side.
func (m *Manager) ClipboardConflicts(sessionID string, request ClipboardTransfer) ([]string, error) {
	client, err := m.getSftpClient(sessionID)
	if err != nil {
		return nil, err
	}
	if request.Destination == "" || len(request.Paths) == 0 {
		return nil, usererr.Coded("sftp.invalid_paste", "Invalid paste parameters")
	}
	var conflicts []string
	seen := map[string]bool{}
	for _, source := range request.Paths {
		name := filepath.Base(source)
		if request.FromRemote {
			name = path.Base(source)
		}
		if !localfs.ValidName(name) {
			return nil, fmt.Errorf("invalid source name %q", name)
		}
		key := name
		if request.FromRemote && runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return nil, fmt.Errorf("duplicate destination name %q", name)
		}
		seen[key] = true
		var statErr error
		if request.FromRemote {
			_, statErr = os.Lstat(filepath.Join(request.Destination, name))
		} else {
			_, statErr = client.Lstat(path.Join(request.Destination, name))
		}
		switch {
		case statErr == nil:
			conflicts = append(conflicts, name)
		case request.FromRemote && !os.IsNotExist(statErr):
			return nil, statErr
		case !request.FromRemote && !errors.Is(statErr, fs.ErrNotExist):
			return nil, statErr
		}
	}
	return conflicts, nil
}

// TransferClipboard stages complete trees, waits for real success, commits with
// rollback, and only then considers removing any cut source. Failed/cancelled
// batches retain all sources, including directories with a partially sent child.
func (m *Manager) TransferClipboard(ctx context.Context, sessionID string, request ClipboardTransfer) error {
	client, err := m.getSftpClient(sessionID)
	if err != nil {
		return err
	}
	conflicts, err := m.ClipboardConflicts(sessionID, request)
	if err != nil {
		return err
	}
	if len(conflicts) != 0 && !request.Overwrite {
		return fmt.Errorf("%s: %w", strings.Join(conflicts, ", "), os.ErrExist)
	}
	var trees []clipboardTree
	for _, source := range request.Paths {
		tree, err := snapshotClipboard(ctx, client, source, request.FromRemote)
		if err != nil {
			return err
		}
		source = tree.Source
		for _, previous := range trees {
			separator := string(filepath.Separator)
			if request.FromRemote {
				separator = "/"
			}
			if strings.HasPrefix(source+separator, previous.Source+separator) || strings.HasPrefix(previous.Source+separator, source+separator) {
				return errors.New("overlapping clipboard source paths")
			}
		}
		trees = append(trees, tree)
	}
	for _, tree := range trees {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.transferClipboardTree(ctx, client, sessionID, request, tree); err != nil {
			return err
		}
	}
	if !request.Move {
		return nil
	}
	// Recheck the whole batch before deleting the first source. This catches
	// edits/new children made while another item was being transferred.
	for _, tree := range trees {
		current, err := snapshotClipboard(ctx, client, tree.Source, request.FromRemote)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(tree, current) {
			return usererr.Coded("sftp.transfer_source_changed", "Source changed during transfer; source kept")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, tree := range trees {
		if request.FromRemote {
			err = client.RemoveAll(tree.Source)
		} else {
			err = os.RemoveAll(tree.Source)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func snapshotClipboard(ctx context.Context, client remotefs.Client, source string, remote bool) (clipboardTree, error) {
	if remote {
		source = path.Clean(source)
	} else {
		var err error
		source, err = filepath.Abs(source)
		if err != nil {
			return clipboardTree{}, err
		}
	}
	name := filepath.Base(source)
	if remote {
		name = path.Base(source)
	}
	if !localfs.ValidName(name) {
		return clipboardTree{}, errors.New("cannot transfer a filesystem root")
	}
	tree := clipboardTree{Source: source, Name: name}
	var visit func(string, string) error
	visit = func(full, relative string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var info os.FileInfo
		var err error
		if remote {
			info, err = client.Lstat(full)
		} else {
			info, err = os.Lstat(full)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("cannot transfer special file or symbolic link %q", full)
		}
		tree.Nodes = append(tree.Nodes, clipboardNode{Rel: relative, Size: info.Size(), Mode: info.Mode(), Mod: info.ModTime().UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
		if !info.IsDir() {
			var input io.ReadCloser
			if remote {
				input, err = client.Open(full)
			} else {
				input, err = os.Open(full)
			}
			if err != nil {
				return err
			}
			hash := sha256.New()
			_, copyErr := io.Copy(hash, &clipboardContextReader{ctx: ctx, reader: input})
			if err := errors.Join(copyErr, input.Close()); err != nil {
				return err
			}
			tree.Nodes[len(tree.Nodes)-1].Hash = fmt.Sprintf("%x", hash.Sum(nil))
			tree.Size += info.Size()
			return nil
		}
		var entries []os.FileInfo
		if remote {
			entries, err = client.ReadDir(full)
		} else {
			var list []os.DirEntry
			list, err = os.ReadDir(full)
			for _, entry := range list {
				var stat os.FileInfo
				stat, err = entry.Info()
				if err != nil {
					break
				}
				entries = append(entries, stat)
			}
		}
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			if !localfs.ValidName(entry.Name()) {
				return fmt.Errorf("invalid child name %q", entry.Name())
			}
			next := filepath.Join(full, entry.Name())
			if remote {
				next = path.Join(full, entry.Name())
			}
			if err := visit(next, path.Join(relative, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(source, ""); err != nil {
		return clipboardTree{}, err
	}
	return tree, nil
}

func (m *Manager) transferClipboardTree(ctx context.Context, client remotefs.Client, sessionID string, request ClipboardTransfer, tree clipboardTree) error {
	var stageDir, destination, staged string
	var err error
	if request.FromRemote {
		if info, statErr := os.Stat(request.Destination); statErr != nil || !info.IsDir() {
			if statErr != nil {
				return statErr
			}
			return errors.New("paste destination is not a directory")
		}
		stageDir, err = os.MkdirTemp(request.Destination, ".vela-paste-*")
		destination = filepath.Join(request.Destination, tree.Name)
		staged = filepath.Join(stageDir, tree.Name)
	} else {
		var info os.FileInfo
		info, err = client.Stat(request.Destination)
		if err == nil && !info.IsDir() {
			return errors.New("paste destination is not a directory")
		}
		if err == nil {
			stageDir = path.Join(request.Destination, ".vela-paste-"+utils.GenerateRandomID())
			err = client.Mkdir(stageDir)
		}
		destination = path.Join(request.Destination, tree.Name)
		staged = path.Join(stageDir, tree.Name)
	}
	if err != nil {
		return err
	}
	keepStage := false
	defer func() {
		if keepStage {
			return
		}
		var cleanup error
		if request.FromRemote {
			cleanup = os.RemoveAll(stageDir)
		} else {
			cleanup = client.RemoveAll(stageDir)
		}
		if cleanup != nil {
			applog.L().Warn("clipboard staging cleanup failed", zap.String("path", stageDir), zap.Error(cleanup))
		}
	}()
	kind, local, remote := transfer.TypeUpload, tree.Source, destination
	if request.FromRemote {
		kind, local, remote = transfer.TypeDownload, destination, tree.Source
	}
	tracker, err := m.newTracker(sessionID, kind, local, remote, tree.Size, transfer.NewOpts{})
	if err != nil {
		return err
	}
	m.notifyQueued(sessionID, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		err := func() error {
			if err := copyClipboardTree(ctx, client, tree, staged, request.FromRemote, tracker); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if tracker.WasCancelled() || tracker.WasInterrupted() {
				return context.Canceled
			}
			current, err := snapshotClipboard(ctx, client, tree.Source, request.FromRemote)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(tree, current) {
				return usererr.Coded("sftp.transfer_source_changed", "Source changed during transfer; source kept")
			}
			if request.FromRemote {
				return localfs.InstallStaged(staged, destination, request.Overwrite)
			}
			keepStage, err = installClipboardRemote(client, staged, destination, stageDir, request.Overwrite)
			return err
		}()
		m.stopTracker(tracker, err)
	}()
	done := make(chan error, 1)
	go func() { done <- tracker.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = m.transfers.Cancel(tracker.ID())
		err = <-done
		if err == nil {
			err = ctx.Err()
		}
	}
	// Wait closes before progress callbacks/queue updates finish. Join the
	// worker too so late cancellation and backup ownership are settled.
	<-finished
	if err != nil {
		return err
	}
	if tracker.WasCancelled() || tracker.WasInterrupted() {
		return context.Canceled
	}
	return ctx.Err()
}

func copyClipboardTree(ctx context.Context, client remotefs.Client, tree clipboardTree, staged string, fromRemote bool, tracker *transfer.Tracker) error {
	for _, node := range tree.Nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if tracker.WasCancelled() || tracker.WasInterrupted() {
			return context.Canceled
		}
		source, target := filepath.Join(tree.Source, filepath.FromSlash(node.Rel)), path.Join(staged, node.Rel)
		if fromRemote {
			source, target = path.Join(tree.Source, node.Rel), filepath.Join(staged, filepath.FromSlash(node.Rel))
		}
		if node.Mode.IsDir() {
			var err error
			if fromRemote {
				err = os.Mkdir(target, 0755)
			} else {
				err = client.Mkdir(target)
			}
			if err != nil {
				return err
			}
			continue
		}
		var reader io.ReadCloser
		var writer io.WriteCloser
		var err error
		if fromRemote {
			reader, err = client.Open(source)
		} else {
			reader, err = os.Open(source)
		}
		if err != nil {
			return err
		}
		if fromRemote {
			writer, err = os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		} else {
			writer, err = client.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		}
		if err != nil {
			_ = reader.Close()
			return err
		}
		hash := sha256.New()
		count, copyErr := io.Copy(io.MultiWriter(writer, hash), &transfer.Reader{Reader: reader, Tracker: tracker})
		err = errors.Join(copyErr, writer.Close(), reader.Close())
		if err != nil {
			return err
		}
		if count != node.Size || fmt.Sprintf("%x", hash.Sum(nil)) != node.Hash {
			return usererr.Coded("sftp.transfer_source_changed", "Source changed during transfer; source kept")
		}
	}
	return nil
}

type clipboardContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *clipboardContextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

func installClipboardRemote(client remotefs.Client, staged, destination, stageDir string, overwrite bool) (bool, error) {
	_, err := client.Lstat(destination)
	if errors.Is(err, fs.ErrNotExist) {
		return false, client.Rename(staged, destination)
	}
	if err != nil {
		return false, err
	}
	if !overwrite {
		return false, fmt.Errorf("%s: %w", destination, os.ErrExist)
	}
	backup := path.Join(stageDir, "previous")
	if backup == staged {
		backup = path.Join(stageDir, "previous-copy")
	}
	if err := client.Rename(destination, backup); err != nil {
		return false, err
	}
	if err := client.Rename(staged, destination); err != nil {
		if restore := client.Rename(backup, destination); restore != nil {
			return true, fmt.Errorf("commit failed: %w; restore failed: %w; previous data retained at %s", err, restore, backup)
		}
		return false, err
	}
	return false, client.RemoveAll(backup)
}
