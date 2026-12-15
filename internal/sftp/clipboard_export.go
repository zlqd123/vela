package sftp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/ilaziness/vela/internal/remotefs"

	"github.com/ilaziness/vela/internal/localfs"
)

// ClipboardExport is a complete, verified local snapshot for the native file
// clipboard. The caller owns the staging directory and must publish Paths only
// after ExportClipboard succeeds. Paths may be copied or modified by the caller.
type ClipboardExport struct {
	Paths []string
	state *clipboardExportState
}

type clipboardExportState struct {
	manager   *Manager
	client    remotefs.Client
	sessionID string
	stageDir  string
	stageInfo os.FileInfo
	paths     []string
	trees     []clipboardTree
	once      sync.Once
	result    error
}

// ExportClipboard downloads a whole remote batch without moving its sources.
// It does not publish the clipboard or clean up the caller's staging directory.
// Call this blocking operation away from the UI thread.
func (m *Manager) ExportClipboard(ctx context.Context, sessionID string, paths []string, stageDir string) (*ClipboardExport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := m.getSftpClient(sessionID)
	if err != nil {
		return nil, err
	}
	if stageDir == "" {
		return nil, errors.New("clipboard export staging directory is required")
	}
	stageDir, err = filepath.Abs(stageDir)
	if err != nil {
		return nil, err
	}
	stageInfo, err := clipboardExportStage(stageDir, nil)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return nil, err
	}
	if len(entries) != 0 || len(paths) == 0 {
		return nil, errors.New("clipboard export requires sources and an empty staging directory")
	}
	// Never retain the caller's slice: the shell operation outlives selection.
	sources := append([]string(nil), paths...)
	var trees []clipboardTree
	var staged []string
	names := map[string]bool{}
	for _, source := range sources {
		tree, err := snapshotClipboardExport(ctx, client, source)
		if err != nil {
			return nil, err
		}
		for _, previous := range trees {
			if strings.HasPrefix(tree.Source+"/", previous.Source+"/") || strings.HasPrefix(previous.Source+"/", tree.Source+"/") {
				return nil, errors.New("overlapping clipboard export sources")
			}
		}
		key := strings.ToLower(tree.Name)
		if names[key] {
			return nil, errors.New("duplicate clipboard export destination")
		}
		names[key] = true
		trees = append(trees, tree)
		staged = append(staged, filepath.Join(stageDir, tree.Name))
	}
	for i := range sources {
		sources[i] = trees[i].Source
	}
	if err := clipboardExportClient(m, sessionID, client); err != nil {
		return nil, err
	}
	if err := m.TransferClipboard(ctx, sessionID, ClipboardTransfer{Paths: sources, Destination: stageDir, FromRemote: true, Move: false}); err != nil {
		return nil, err
	}
	// Recheck the whole batch against the snapshot taken BEFORE TransferClipboard,
	// not merely the individual tree snapshots the transfer takes internally.
	if err := checkClipboardExportSources(ctx, client, trees); err != nil {
		return nil, err
	}
	for i, tree := range trees {
		local, err := snapshotClipboard(ctx, client, staged[i], false)
		if err != nil {
			return nil, err
		}
		if !clipboardExportContentEqual(tree, local) {
			return nil, errors.New("clipboard export staged content differs from source snapshot")
		}
	}
	if _, err := clipboardExportStage(stageDir, stageInfo); err != nil {
		return nil, err
	}
	entries, err = os.ReadDir(stageDir)
	if err != nil {
		return nil, err
	}
	if len(entries) != len(trees) {
		return nil, errors.New("clipboard export staging directory changed")
	}
	if err := clipboardExportClient(m, sessionID, client); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &ClipboardExport{Paths: append([]string(nil), staged...), state: &clipboardExportState{
		manager: m, client: client, sessionID: sessionID, stageDir: stageDir,
		stageInfo: stageInfo, paths: staged, trees: trees,
	}}, nil
}

// FinishClipboardExportMove may be called ONLY after the native IDataObject has
// confirmed an external MOVE. Every staged top-level item must actually be gone.
// The first completion attempt is terminal, including errors; later callbacks
// return its result and never repeat a deletion. The staging root is not removed.
func (m *Manager) FinishClipboardExportMove(ctx context.Context, sessionID string, export *ClipboardExport) error {
	if export == nil || export.state == nil || export.state.manager != m || export.state.sessionID != sessionID {
		return errors.New("invalid clipboard export ticket")
	}
	state := export.state
	state.once.Do(func() { state.result = state.finish(ctx) })
	return state.result
}

func (state *clipboardExportState) finish(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A deleted/replaced stage root is ambiguous (for example caller cleanup),
	// rather than proof that Explorer moved every exported item.
	if _, err := clipboardExportStage(state.stageDir, state.stageInfo); err != nil {
		return err
	}
	for _, staged := range state.paths {
		if _, err := os.Lstat(staged); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return errors.New("clipboard export was not completely moved; remote sources kept")
		}
	}
	if err := clipboardExportClient(state.manager, state.sessionID, state.client); err != nil {
		return err
	}
	if err := checkClipboardExportSources(ctx, state.client, state.trees); err != nil {
		return err
	}
	if err := clipboardExportClient(state.manager, state.sessionID, state.client); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// SFTP has no atomic compare-and-delete across a batch. Validate everything
	// before the first delete, use only the original connection, and never retry
	// this phase after a partial/protocol error.
	for _, tree := range state.trees {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := state.client.RemoveAll(tree.Source); err != nil {
			return err
		}
	}
	return nil
}

func clipboardExportClient(m *Manager, sessionID string, original remotefs.Client) error {
	client, err := m.getSftpClient(sessionID)
	if err != nil {
		return err
	}
	if client != original {
		return errors.New("clipboard export connection changed; remote sources kept")
	}
	return nil
}

func clipboardExportStage(stageDir string, original os.FileInfo) (os.FileInfo, error) {
	if filepath.Dir(stageDir) == stageDir {
		return nil, errors.New("clipboard export staging directory cannot be a filesystem root")
	}
	info, err := os.Lstat(stageDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || original != nil && !os.SameFile(original, info) {
		return nil, errors.New("clipboard export staging directory is not the original real directory")
	}
	return info, nil
}

func checkClipboardExportSources(ctx context.Context, client remotefs.Client, trees []clipboardTree) error {
	for _, tree := range trees {
		current, err := snapshotClipboardExport(ctx, client, tree.Source)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(tree, current) {
			return errors.New("clipboard export source changed; remote sources kept")
		}
	}
	return ctx.Err()
}

func snapshotClipboardExport(ctx context.Context, client remotefs.Client, source string) (clipboardTree, error) {
	if !path.IsAbs(source) || path.Clean(source) == "/" {
		return clipboardTree{}, errors.New("clipboard export requires absolute non-root remote sources")
	}
	source = path.Clean(source)
	// Leaf-only Lstat would still follow a symbolic-link ancestor. Reject those
	// aliases too, so a later connection/path change cannot redirect removal.
	current := "/"
	for _, component := range strings.Split(strings.TrimPrefix(source, "/"), "/") {
		if err := ctx.Err(); err != nil {
			return clipboardTree{}, err
		}
		current = path.Join(current, component)
		info, err := client.Lstat(current)
		if err != nil {
			return clipboardTree{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return clipboardTree{}, errors.New("cannot export a symbolic-link source path")
		}
	}
	tree, err := snapshotClipboard(ctx, client, source, true)
	if err != nil {
		return clipboardTree{}, err
	}
	seen := map[string]bool{}
	for _, node := range tree.Nodes {
		name := tree.Name
		if node.Rel != "" {
			name = path.Base(node.Rel)
		}
		if !clipboardExportWindowsName(name) {
			return clipboardTree{}, fmt.Errorf("invalid Windows clipboard filename %q", name)
		}
		key := strings.ToLower(node.Rel)
		if seen[key] {
			return clipboardTree{}, errors.New("case-insensitive clipboard export name collision")
		}
		seen[key] = true
	}
	return tree, nil
}

func clipboardExportWindowsName(name string) bool {
	if !localfs.ValidName(name) || strings.ContainsAny(name, "<>:\"|?*") || strings.TrimRight(name, ". ") != name {
		return false
	}
	for _, char := range name {
		if char < 32 {
			return false
		}
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len([]rune(base)) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		last := []rune(base)[3]
		if last >= '1' && last <= '9' || last == '¹' || last == '²' || last == '³' {
			return false
		}
	}
	return true
}

// Remote and local directory sizes, modes and timestamps are not portable.
// Only tree shape, entry kind, and regular-file size/content describe the copy.
func clipboardExportContentEqual(remote, local clipboardTree) bool {
	if remote.Name != local.Name || len(remote.Nodes) != len(local.Nodes) {
		return false
	}
	for i, before := range remote.Nodes {
		after := local.Nodes[i]
		if before.Rel != after.Rel || before.Mode.IsDir() != after.Mode.IsDir() {
			return false
		}
		if !before.Mode.IsDir() && (before.Size != after.Size || before.Hash != after.Hash) {
			return false
		}
	}
	return true
}
