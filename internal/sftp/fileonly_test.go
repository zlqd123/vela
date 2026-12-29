package sftp

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
)

func filesOnlyServer(t *testing.T, alter func(*pkgsftp.Handlers)) (*Manager, *pkgsftp.Client) {
	t.Helper()
	manager, client := clipboardServer(t, func(h *pkgsftp.Handlers) {
		addFilesOnlyModes(h)
		if alter != nil {
			alter(h)
		}
	}, nil)
	var execCalls atomic.Int64
	manager.execFn = func(context.Context, string, string, time.Duration, int) (string, error) {
		execCalls.Add(1)
		return "", errors.New("unexpected remote exec")
	}
	if err := manager.ConnectFilesOnly("s", "files-owner"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if got := execCalls.Load(); got != 0 {
			t.Errorf("files-only session called execFn %d times", got)
		}
	})
	return manager, client
}

func assertRemoteLink(t *testing.T, client *pkgsftp.Client, name, want string) {
	t.Helper()
	info, err := client.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink: %v %v", name, info, err)
	}
	got, err := client.ReadLink(name)
	if err != nil || got != want {
		t.Fatalf("ReadLink(%s) = %q, %v; want %q", name, got, err, want)
	}
}

func assertNoPasteStage(t *testing.T, client *pkgsftp.Client) {
	t.Helper()
	entries, err := client.ReadDir("/destination")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".vela-paste-") {
			t.Errorf("staging leaked: %s", entry.Name())
		}
	}
}

func TestFilesOnlyCopyAndMoveProtocol(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			manager, client := filesOnlyServer(t, nil)
			putRemote(t, client, "/source/数据.txt", strings.Repeat("streamed contents", 10000))
			putRemote(t, client, "/source/tree/sub/child.txt", "nested")
			putRemote(t, client, "/outside/untouched.txt", "outside")
			if err := client.Symlink("/outside", "/source/tree/link"); err != nil {
				t.Fatal(err)
			}
			if err := client.Symlink("missing-target", "/source/dangling"); err != nil {
				t.Fatal(err)
			}
			if err := client.Mkdir("/destination"); err != nil {
				t.Fatal(err)
			}
			sources := []string{"/source/数据.txt", "/source/tree", "/source/dangling"}
			var err error
			if move {
				err = manager.MoveRemotePaths("s", sources, "/destination")
			} else {
				err = manager.CopyRemotePaths("s", sources, "/destination")
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := getRemote(t, client, "/destination/数据.txt"); got != strings.Repeat("streamed contents", 10000) {
				t.Fatal("streamed file differs")
			}
			if got := getRemote(t, client, "/destination/tree/sub/child.txt"); got != "nested" {
				t.Fatal(got)
			}
			assertRemoteLink(t, client, "/destination/tree/link", "/outside")
			assertRemoteLink(t, client, "/destination/dangling", "missing-target")
			if getRemote(t, client, "/outside/untouched.txt") != "outside" {
				t.Fatal("copy followed symlink")
			}
			for _, source := range sources {
				_, err := client.Lstat(source)
				if move && !errors.Is(err, fs.ErrNotExist) || !move && err != nil {
					t.Errorf("source %s move=%v: %v", source, move, err)
				}
			}
			assertNoPasteStage(t, client)
		})
	}
}

func TestFilesOnlyOverwriteSemantics(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy-merge", true: "move-replace"}[move], func(t *testing.T) {
			manager, client := filesOnlyServer(t, nil)
			for name, data := range map[string]string{
				"/source/tree/sub/new.txt": "new", "/source/tree/same.txt": "new same",
				"/destination/tree/old.txt": "old", "/destination/tree/same.txt": "old same",
				"/source/file": "file", "/destination/file/child": "old child",
				"/source/dir/new.txt": "dir child", "/destination/dir": "old file",
				"/source/link-target": "replacement", "/outside/keep": "safe",
			} {
				putRemote(t, client, name, data)
			}
			if err := client.Symlink("/outside", "/destination/link-target"); err != nil {
				t.Fatal(err)
			}
			sources := []string{"/source/tree", "/source/file", "/source/dir", "/source/link-target"}
			conflicts, err := manager.RemotePasteConflicts("s", "/destination", sources)
			if err != nil || len(conflicts) != len(sources) {
				t.Fatalf("conflicts=%v err=%v", conflicts, err)
			}
			if move {
				err = manager.MoveRemotePaths("s", sources, "/destination")
			} else {
				err = manager.CopyRemotePaths("s", sources, "/destination")
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]string{
				"tree/sub/new.txt": "new", "tree/same.txt": "new same", "file": "file", "dir/new.txt": "dir child", "link-target": "replacement",
			} {
				if got := getRemote(t, client, path.Join("/destination", name)); got != want {
					t.Errorf("%s=%q", name, got)
				}
			}
			_, err = client.Lstat("/destination/tree/old.txt")
			if move && !errors.Is(err, fs.ErrNotExist) || !move && err != nil {
				t.Errorf("directory merge move=%v: %v", move, err)
			}
			if getRemote(t, client, "/outside/keep") != "safe" {
				t.Fatal("overwrite followed destination symlink")
			}
			assertNoPasteStage(t, client)
		})
	}
}

func TestFilesOnlyPartialCopyFailureKeepsSourceAndTarget(t *testing.T) {
	manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) {
		h.FilePut = clipboardWriterHook{base: h.FilePut, hook: func(r *pkgsftp.Request) error {
			if strings.Contains(r.Filepath, ".vela-paste-") && strings.HasSuffix(r.Filepath, "/b.txt") {
				return os.ErrPermission
			}
			return nil
		}}
	})
	putRemote(t, client, "/source/tree/a.txt", "a")
	putRemote(t, client, "/source/tree/b.txt", "b")
	putRemote(t, client, "/destination/tree/old.txt", "old")
	if err := manager.CopyRemotePaths("s", []string{"/source/tree"}, "/destination"); err == nil {
		t.Fatal("partial copy succeeded")
	}
	if getRemote(t, client, "/source/tree/a.txt") != "a" || getRemote(t, client, "/source/tree/b.txt") != "b" || getRemote(t, client, "/destination/tree/old.txt") != "old" {
		t.Fatal("failure changed source or target")
	}
	if _, err := client.Lstat("/destination/tree/a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial target installed: %v", err)
	}
	assertNoPasteStage(t, client)
}

func TestFilesOnlyMoveRenameFailureRestoresTarget(t *testing.T) {
	manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) {
		h.FileCmd = clipboardCmdHook{base: h.FileCmd, hook: func(r *pkgsftp.Request) error {
			if r.Method == "Rename" && r.Filepath == "/source/tree" {
				return os.ErrPermission
			}
			return nil
		}}
	})
	putRemote(t, client, "/source/tree/new.txt", "new")
	putRemote(t, client, "/destination/tree/old.txt", "old")
	if err := manager.MoveRemotePaths("s", []string{"/source/tree"}, "/destination"); err == nil {
		t.Fatal("rename failure succeeded")
	}
	if getRemote(t, client, "/source/tree/new.txt") != "new" || getRemote(t, client, "/destination/tree/old.txt") != "old" {
		t.Fatal("failed cut lost source or old target")
	}
	assertNoPasteStage(t, client)
}

func TestFilesOnlyCancellationAndOperationExclusion(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var blockOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) {
		h.FilePut = clipboardWriterHook{base: h.FilePut, hook: func(r *pkgsftp.Request) error {
			if strings.Contains(r.Filepath, ".vela-paste-") {
				blockOnce.Do(func() { close(entered); <-release })
			}
			return nil
		}}
	})
	putRemote(t, client, "/source/file", "new data")
	putRemote(t, client, "/destination/file", "old data")
	done := make(chan error, 1)
	go func() { done <- manager.CopyRemotePaths("s", []string{"/source/file"}, "/destination") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("copy never started")
	}
	if err := manager.MoveRemotePaths("s", []string{"/source/file"}, "/destination"); err == nil {
		t.Error("second operation accepted")
	}
	manager.CancelRemoteOp("s")
	unblock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not settle")
	}
	if getRemote(t, client, "/source/file") != "new data" || getRemote(t, client, "/destination/file") != "old data" {
		t.Fatal("cancel changed data")
	}
	if _, ok := manager.execCancels.Load("s"); ok {
		t.Fatal("cancel registration leaked")
	}
	assertNoPasteStage(t, client)
	if err := manager.CopyRemotePaths("s", []string{"/source/file"}, "/destination"); err != nil {
		t.Fatalf("session unusable after cancellation: %v", err)
	}
}

func TestFilesOnlyRejectsAllRemoteExec(t *testing.T) {
	manager, client := filesOnlyServer(t, nil)
	putRemote(t, client, "/source/file.txt", "data")
	if err := manager.Connect("s", "owner-update"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.execRemote("s", "touch /should-not-exist"); err == nil || !strings.Contains(err.Error(), "SFTP-only") {
		t.Fatalf("exec error=%v", err)
	}
	if _, err := manager.CompressRemote("s", "/source", []string{"file.txt"}, ArchZip); err == nil {
		t.Fatal("compress accepted")
	}
	if err := manager.ExtractRemote("s", []string{"/source/archive.zip"}, ""); err == nil {
		t.Fatal("extract accepted")
	}
	if manager.ownerKey("s") != "owner-update" || !manager.isFilesOnly("s") {
		t.Fatal("Connect downgraded restricted session or lost owner")
	}
}

func TestSSHRemotePasteStillUsesCommands(t *testing.T) {
	manager, client := clipboardServer(t, nil, nil)
	putRemote(t, client, "/source/file.txt", "data")
	if err := client.Mkdir("/destination"); err != nil {
		t.Fatal(err)
	}
	var commands []string
	manager.execFn = func(_ context.Context, _ string, command string, _ time.Duration, _ int) (string, error) {
		commands = append(commands, command)
		return "", nil
	}
	if err := manager.Connect("s", "ssh-owner"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CopyRemotePaths("s", []string{"/source/file.txt"}, "/destination"); err != nil {
		t.Fatal(err)
	}
	if err := manager.MoveRemotePaths("s", []string{"/source/file.txt"}, "/destination"); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || commands[0] != buildCopyCmd([]string{"/source/file.txt"}, "/destination") || commands[1] != buildMoveCmd([]string{"/source/file.txt"}, "/destination") {
		t.Fatalf("SSH commands changed: %v", commands)
	}
	if manager.isFilesOnly("s") {
		t.Fatal("ordinary Connect marked files-only")
	}
}
