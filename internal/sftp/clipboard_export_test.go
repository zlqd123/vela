package sftp

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	pkgsftp "github.com/pkg/sftp"

	"github.com/ilaziness/vela/internal/transfer"
)

func clipboardExportFixture(t *testing.T, update func(transfer.ProgressData)) (*Manager, *pkgsftp.Client, []string, string) {
	t.Helper()
	manager, client := clipboardServer(t, nil, update)
	putRemote(t, client, "/source/数据.txt", "unicode data")
	putRemote(t, client, "/source/tree/sub/child.txt", "nested data")
	if err := client.Mkdir("/source/tree/empty"); err != nil {
		t.Fatal(err)
	}
	return manager, client, []string{"/source/数据.txt", "/source/tree"}, t.TempDir()
}

func clipboardExportRemoveStaged(t *testing.T, paths []string) {
	t.Helper()
	for _, staged := range paths {
		if err := os.RemoveAll(staged); err != nil {
			t.Fatal(err)
		}
	}
}

func clipboardExportAssertOriginals(t *testing.T, client *pkgsftp.Client) {
	t.Helper()
	if got := getRemote(t, client, "/source/数据.txt"); got != "unicode data" {
		t.Fatalf("original bytes=%q", got)
	}
	if got := getRemote(t, client, "/source/tree/sub/child.txt"); got != "nested data" {
		t.Fatalf("original tree bytes=%q", got)
	}
}

func TestClipboardExportCompleteFilesAndTrees(t *testing.T) {
	manager, client, sources, stage := clipboardExportFixture(t, nil)
	export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Paths) != 2 || export.Paths[0] != filepath.Join(stage, "数据.txt") || export.Paths[1] != filepath.Join(stage, "tree") {
		t.Fatalf("staged paths=%v", export.Paths)
	}
	if got := getLocal(t, export.Paths[0]); got != "unicode data" {
		t.Fatalf("staged bytes=%q", got)
	}
	if got := getLocal(t, filepath.Join(export.Paths[1], "sub", "child.txt")); got != "nested data" {
		t.Fatalf("staged child=%q", got)
	}
	if info, err := os.Stat(filepath.Join(export.Paths[1], "empty")); err != nil || !info.IsDir() {
		t.Fatalf("staged empty directory info=%v err=%v", info, err)
	}
	clipboardExportAssertOriginals(t, client)
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 2 {
		t.Fatalf("stage entries=%v err=%v", entries, err)
	}
	// The source selection and caller-facing paths must not alias private state.
	sources[0] = "/never-delete"
	export.Paths[0] = filepath.Join(t.TempDir(), "absent")
	if err := manager.FinishClipboardExportMove(context.Background(), "s", export); err == nil {
		t.Fatal("mutated public Paths bypassed the actual staged-source check")
	}
	clipboardExportAssertOriginals(t, client)
}

func TestClipboardExportMoveSuccessAndDuplicateCallback(t *testing.T) {
	manager, client, sources, stage := clipboardExportFixture(t, nil)
	export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
	if err != nil {
		t.Fatal(err)
	}
	staged := append([]string(nil), export.Paths...)
	sources[0], export.Paths[0] = "/other-source", filepath.Join(stage, "not-authoritative")
	clipboardExportRemoveStaged(t, staged) // Simulate Explorer's confirmed completed move.
	var workers sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- manager.FinishClipboardExportMove(context.Background(), "s", export)
		}()
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{"/source/数据.txt", "/source/tree"} {
		if _, err := client.Lstat(source); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("moved original %s still exists: %v", source, err)
		}
	}
	if info, err := os.Stat(stage); err != nil || !info.IsDir() {
		t.Fatalf("caller-owned stage root removed: %v", err)
	}
	putRemote(t, client, "/source/数据.txt", "later unrelated replacement")
	if err := manager.FinishClipboardExportMove(context.Background(), "s", export); err != nil {
		t.Fatal(err)
	}
	if got := getRemote(t, client, "/source/数据.txt"); got != "later unrelated replacement" {
		t.Fatal("duplicate callback deleted a later replacement")
	}
}

func TestClipboardExportIncompleteExternalMoveRetainsEntireBatch(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "all-staged", true: "partial-move"}[partial], func(t *testing.T) {
			manager, client, sources, stage := clipboardExportFixture(t, nil)
			export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
			if err != nil {
				t.Fatal(err)
			}
			if partial {
				clipboardExportRemoveStaged(t, export.Paths[:1])
			}
			first := manager.FinishClipboardExportMove(context.Background(), "s", export)
			if first == nil {
				t.Fatal("incomplete external move accepted")
			}
			clipboardExportAssertOriginals(t, client)
			clipboardExportRemoveStaged(t, export.Paths)
			if later := manager.FinishClipboardExportMove(context.Background(), "s", export); !errors.Is(later, first) {
				t.Fatalf("failed callback retried: first=%v later=%v", first, later)
			}
			clipboardExportAssertOriginals(t, client)
		})
	}
}

func TestClipboardExportRemoteChangesRetainEntireBatch(t *testing.T) {
	for _, change := range []string{"same-size-content", "metadata", "new-child"} {
		t.Run(change, func(t *testing.T) {
			manager, client, sources, stage := clipboardExportFixture(t, nil)
			var metadataChanged atomic.Bool
			if change == "metadata" {
				// pkg/sftp's example server intentionally ignores chmod/mtime Setstat.
				// Change the protocol-visible FileInfo instead of assuming chmod works.
				manager, client = clipboardServer(t, func(handlers *pkgsftp.Handlers) {
					handlers.FileList = clipboardExportMetadataLister{base: handlers.FileList, changed: &metadataChanged}
				}, nil)
				putRemote(t, client, "/source/数据.txt", "unicode data")
				putRemote(t, client, "/source/tree/sub/child.txt", "nested data")
			}
			export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
			if err != nil {
				t.Fatal(err)
			}
			clipboardExportRemoveStaged(t, export.Paths)
			switch change {
			case "same-size-content":
				info, err := client.Stat("/source/tree/sub/child.txt")
				if err != nil {
					t.Fatal(err)
				}
				putRemote(t, client, "/source/tree/sub/child.txt", "edited data")
				if err := client.Chtimes("/source/tree/sub/child.txt", info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			case "metadata":
				metadataChanged.Store(true)
			case "new-child":
				putRemote(t, client, "/source/tree/new-child", "new")
			}
			if err := manager.FinishClipboardExportMove(context.Background(), "s", export); err == nil {
				t.Fatal("changed remote batch accepted")
			}
			if getRemote(t, client, "/source/数据.txt") != "unicode data" {
				t.Fatal("unchanged first source deleted before checking whole batch")
			}
			if _, err := client.Lstat("/source/tree"); err != nil {
				t.Fatal("changed original tree deleted")
			}
		})
	}
}

func TestClipboardExportCancellationAndConnectionIdentity(t *testing.T) {
	manager, client, sources, stage := clipboardExportFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if export, err := manager.ExportClipboard(ctx, "s", sources, stage); !errors.Is(err, context.Canceled) || export != nil {
		t.Fatalf("cancelled export=%v err=%v", export, err)
	}
	export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
	if err != nil {
		t.Fatal(err)
	}
	clipboardExportRemoveStaged(t, export.Paths)
	if err := manager.FinishClipboardExportMove(ctx, "s", export); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled finish=%v", err)
	}
	if err := manager.FinishClipboardExportMove(context.Background(), "s", export); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled terminal callback was retried")
	}
	clipboardExportAssertOriginals(t, client)

	export, err = manager.ExportClipboard(context.Background(), "s", sources, stage)
	if err != nil {
		t.Fatal(err)
	}
	clipboardExportRemoveStaged(t, export.Paths)
	other, differentHost := clipboardServer(t, nil, nil)
	putRemote(t, differentHost, "/source/数据.txt", "different host")
	manager.clients.Store("s", differentHost)
	if err := manager.FinishClipboardExportMove(context.Background(), "s", export); err == nil {
		t.Fatal("reconnected session accepted")
	}
	clipboardExportAssertOriginals(t, client)
	if got := getRemote(t, differentHost, "/source/数据.txt"); got != "different host" {
		t.Fatal("reconnected host was modified")
	}
	if err := other.FinishClipboardExportMove(context.Background(), "s", export); err == nil {
		t.Fatal("different manager accepted ticket")
	}
	if err := manager.FinishClipboardExportMove(context.Background(), "other-session", export); err == nil {
		t.Fatal("different session accepted ticket")
	}
	if err := manager.FinishClipboardExportMove(context.Background(), "s", &ClipboardExport{Paths: []string{stage}}); err == nil {
		t.Fatal("unissued ticket accepted")
	}
}

func TestClipboardExportRejectsUnsafeInputsBeforeStaging(t *testing.T) {
	manager, client, _, _ := clipboardExportFixture(t, nil)
	putRemote(t, client, "/other/数据.txt", "collision")
	putRemote(t, client, "/source/case/A", "one")
	putRemote(t, client, "/source/case/a", "two")
	putRemote(t, client, "/source/CON.txt", "device")
	putRemote(t, client, "/source/invalid/name:stream", "invalid")
	if err := client.Symlink("/source/tree", "/alias"); err != nil {
		t.Fatal(err)
	}
	for name, sources := range map[string][]string{
		"empty": nil, "root": {"/"}, "relative": {"source/tree"},
		"duplicate": {"/source/tree", "/source/tree/."},
		"overlap":   {"/source/tree", "/source/tree/sub/child.txt"},
		"same-name": {"/source/数据.txt", "/other/数据.txt"},
		"symlink":   {"/alias"}, "symlink-parent": {"/alias/sub/child.txt"},
		"case-collision": {"/source/case"}, "device": {"/source/CON.txt"},
		"invalid-child": {"/source/invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			stage := t.TempDir()
			if export, err := manager.ExportClipboard(context.Background(), "s", sources, stage); err == nil || export != nil {
				t.Fatalf("unsafe export=%v err=%v", export, err)
			}
			if entries, err := os.ReadDir(stage); err != nil || len(entries) != 0 {
				t.Fatalf("unsafe request wrote staging: %v %v", entries, err)
			}
		})
	}
	nonempty := t.TempDir()
	putLocal(t, filepath.Join(nonempty, "keep"), "caller data")
	if export, err := manager.ExportClipboard(context.Background(), "s", []string{"/source/tree"}, nonempty); err == nil || export != nil {
		t.Fatal("non-empty staging accepted")
	}
	if getLocal(t, filepath.Join(nonempty, "keep")) != "caller data" {
		t.Fatal("caller-owned data modified")
	}
	clipboardExportAssertOriginals(t, client)
}

type clipboardExportMetadataLister struct {
	base    pkgsftp.FileLister
	changed *atomic.Bool
}

func (l clipboardExportMetadataLister) Filelist(request *pkgsftp.Request) (pkgsftp.ListerAt, error) {
	entries, err := l.base.Filelist(request)
	if err != nil {
		return nil, err
	}
	return clipboardExportMetadataList{base: entries, changed: l.changed}, nil
}

type clipboardExportMetadataList struct {
	base    pkgsftp.ListerAt
	changed *atomic.Bool
}

func (l clipboardExportMetadataList) ListAt(entries []os.FileInfo, offset int64) (int, error) {
	n, err := l.base.ListAt(entries, offset)
	if l.changed.Load() {
		for i := 0; i < n; i++ {
			if entries[i].Name() == "child.txt" {
				entries[i] = clipboardExportMetadataInfo{FileInfo: entries[i]}
			}
		}
	}
	return n, err
}

type clipboardExportMetadataInfo struct{ os.FileInfo }

func (info clipboardExportMetadataInfo) Mode() os.FileMode { return info.FileInfo.Mode() ^ 0100 }

type clipboardExportReaderHook struct {
	base pkgsftp.FileReader
	hook func(*pkgsftp.Request) error
}

func (hook clipboardExportReaderHook) Fileread(request *pkgsftp.Request) (io.ReaderAt, error) {
	if err := hook.hook(request); err != nil {
		return nil, err
	}
	return hook.base.Fileread(request)
}

func TestClipboardExportPartialDownloadFailureDoesNotPublish(t *testing.T) {
	var reads atomic.Int32
	manager, client := clipboardServer(t, func(handlers *pkgsftp.Handlers) {
		handlers.FileGet = clipboardExportReaderHook{base: handlers.FileGet, hook: func(request *pkgsftp.Request) error {
			if request.Filepath == "/source/b.txt" && reads.Add(1) >= 3 {
				return os.ErrPermission
			}
			return nil
		}}
	}, nil)
	putRemote(t, client, "/source/a.txt", "a")
	putRemote(t, client, "/source/b.txt", "b")
	stage := t.TempDir()
	if export, err := manager.ExportClipboard(context.Background(), "s", []string{"/source/a.txt", "/source/b.txt"}, stage); err == nil || export != nil {
		t.Fatalf("failed download published ticket=%v err=%v", export, err)
	}
	if _, err := client.Stat("/source/a.txt"); err != nil {
		t.Fatal("first original removed after second download failed")
	}
	if _, err := client.Stat("/source/b.txt"); err != nil {
		t.Fatal("failed source removed")
	}
}

func TestClipboardExportChecksInitialWholeBatchAndStagedBytes(t *testing.T) {
	for _, tamper := range []string{"remote", "staged", "cancel"} {
		t.Run(tamper, func(t *testing.T) {
			stage := t.TempDir()
			var once sync.Once
			var client *pkgsftp.Client
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var hookErr error
			manager, connection := clipboardServer(t, nil, func(progress transfer.ProgressData) {
				if progress.Done && progress.Error == "" {
					once.Do(func() {
						switch tamper {
						case "staged":
							hookErr = os.WriteFile(filepath.Join(stage, "a.txt"), []byte("x"), 0600)
						case "remote":
							var file *pkgsftp.File
							file, hookErr = client.OpenFile("/source/a.txt", os.O_WRONLY|os.O_TRUNC)
							if hookErr == nil {
								_, writeErr := file.Write([]byte("x"))
								hookErr = errors.Join(writeErr, file.Close())
							}
						case "cancel":
							cancel()
						}
					})
				}
			})
			client = connection
			putRemote(t, client, "/source/a.txt", "a")
			putRemote(t, client, "/source/b.txt", "b")
			export, err := manager.ExportClipboard(ctx, "s", []string{"/source/a.txt", "/source/b.txt"}, stage)
			if hookErr != nil {
				t.Fatal(hookErr)
			}
			if err == nil || export != nil {
				t.Fatalf("tampered export=%v err=%v", export, err)
			}
			for _, source := range []string{"/source/a.txt", "/source/b.txt"} {
				if _, err := client.Stat(source); err != nil {
					t.Fatalf("failed export deleted %s: %v", source, err)
				}
			}
		})
	}
}

func TestClipboardExportRejectsMissingOrReplacedStageRoot(t *testing.T) {
	manager, client, sources, stage := clipboardExportFixture(t, nil)
	export, err := manager.ExportClipboard(context.Background(), "s", sources, stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(stage); err != nil {
		t.Fatal(err)
	}
	if err := manager.FinishClipboardExportMove(context.Background(), "s", export); err == nil {
		t.Fatal("caller cleanup was mistaken for a shell move")
	}
	clipboardExportAssertOriginals(t, client)
}

func TestClipboardExportFinishCancellationDuringSnapshotKeepsEntireBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelOnRead atomic.Bool
	manager, client := clipboardServer(t, func(handlers *pkgsftp.Handlers) {
		handlers.FileGet = clipboardExportReaderHook{base: handlers.FileGet, hook: func(request *pkgsftp.Request) error {
			if request.Filepath == "/source/b.txt" && cancelOnRead.Load() {
				cancel()
			}
			return nil
		}}
	}, nil)
	putRemote(t, client, "/source/a.txt", "a")
	putRemote(t, client, "/source/b.txt", "b")
	export, err := manager.ExportClipboard(context.Background(), "s", []string{"/source/a.txt", "/source/b.txt"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clipboardExportRemoveStaged(t, export.Paths)
	cancelOnRead.Store(true)
	if err := manager.FinishClipboardExportMove(ctx, "s", export); !errors.Is(err, context.Canceled) {
		t.Fatalf("snapshot cancellation=%v", err)
	}
	for _, source := range []string{"/source/a.txt", "/source/b.txt"} {
		if _, err := client.Lstat(source); err != nil {
			t.Fatalf("cancelled whole-batch check deleted %s: %v", source, err)
		}
	}
}

func TestClipboardExportContentComparisonIgnoresLocalMetadata(t *testing.T) {
	remote := clipboardTree{Name: "tree", Nodes: []clipboardNode{
		{Rel: "", Mode: os.ModeDir | 0700, Size: 4096, Mod: "remote"},
		{Rel: "file", Mode: 0600, Size: 4, Mod: "remote", Hash: "bytes"},
	}}
	local := clipboardTree{Name: "tree", Nodes: []clipboardNode{
		{Rel: "", Mode: os.ModeDir | 0755, Size: 0, Mod: "local"},
		{Rel: "file", Mode: 0644, Size: 4, Mod: "local", Hash: "bytes"},
	}}
	if !clipboardExportContentEqual(remote, local) {
		t.Fatal("irrelevant local metadata rejected")
	}
	local.Nodes[1].Hash = "different"
	if clipboardExportContentEqual(remote, local) {
		t.Fatal("different staged content accepted")
	}
	for _, name := range []string{"name:stream", "CON.txt", "LPT²", "trailing.", "trailing ", "a?", "a\x01", "a/b", "a\\b"} {
		if clipboardExportWindowsName(name) {
			t.Fatalf("unsafe Windows name %q accepted", name)
		}
	}
	if !clipboardExportWindowsName("中文.txt") || !clipboardExportWindowsName(strings.Repeat("a", 10)) {
		t.Fatal("ordinary Windows name rejected")
	}
}
