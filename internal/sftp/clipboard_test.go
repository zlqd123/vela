package sftp

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	pkgsftp "github.com/pkg/sftp"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/transfer"
)

func clipboardServer(t *testing.T, alter func(*pkgsftp.Handlers), update func(transfer.ProgressData)) (*Manager, *pkgsftp.Client) {
	t.Helper()
	handlers := pkgsftp.InMemHandler()
	if alter != nil {
		alter(&handlers)
	}
	clientConn, serverConn := net.Pipe()
	server := pkgsftp.NewRequestServer(serverConn, handlers)
	go func() { _ = server.Serve() }()
	t.Cleanup(func() { _ = clientConn.Close(); _ = server.Close() })
	client, err := pkgsftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	mgr := NewManager(zap.NewNop(), nil, transfer.NewRegistry(update), nil)
	mgr.clients.Store("s", client)
	return mgr, client
}

func putRemote(t *testing.T, client *pkgsftp.Client, name, content string) {
	t.Helper()
	if err := client.MkdirAll(path.Dir(name)); err != nil {
		t.Fatal(err)
	}
	file, err := client.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write([]byte(content))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
}
func getRemote(t *testing.T, client *pkgsftp.Client, name string) string {
	t.Helper()
	file, err := client.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func putLocal(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func getLocal(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestClipboardCrossPaneCopyAndCutFilesAndDirectories(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, move := range []bool{false, true} {
			t.Run(strings.Join([]string{map[bool]string{false: "upload", true: "download"}[remote], map[bool]string{false: "copy", true: "cut"}[move]}, "-"), func(t *testing.T) {
				mgr, client := clipboardServer(t, nil, nil)
				local := t.TempDir()
				if err := client.MkdirAll("/destination"); err != nil {
					t.Fatal(err)
				}
				var sources []string
				fixtures := map[string]string{"数据.txt": "unicode contents", "资料/sub/文件.txt": "nested data"}
				for name, data := range fixtures {
					if remote {
						putRemote(t, client, "/source/"+name, data)
					} else {
						putLocal(t, filepath.Join(local, filepath.FromSlash(name)), data)
					}
				}
				if remote {
					sources = []string{"/source/数据.txt", "/source/资料"}
				} else {
					sources = []string{filepath.Join(local, "数据.txt"), filepath.Join(local, "资料")}
				}
				destination := "/destination"
				if remote {
					destination = t.TempDir()
				}
				if err := mgr.TransferClipboard(context.Background(), "s", ClipboardTransfer{Paths: sources, Destination: destination, FromRemote: remote, Move: move}); err != nil {
					t.Fatal(err)
				}
				for name, want := range fixtures {
					var got string
					if remote {
						got = getLocal(t, filepath.Join(destination, filepath.FromSlash(name)))
					} else {
						got = getRemote(t, client, destination+"/"+name)
					}
					if got != want {
						t.Errorf("%s = %q", name, got)
					}
				}
				for _, source := range sources {
					var err error
					if remote {
						_, err = client.Stat(source)
					} else {
						_, err = os.Stat(source)
					}
					notExist := os.IsNotExist
					if remote {
						notExist = func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
					}
					if move && !notExist(err) || !move && err != nil {
						t.Errorf("source %s move=%v err=%v", source, move, err)
					}
				}
			})
		}
	}
}

func TestClipboardConflictSkipKeepsSourcesAndDestination(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "download"}[remote], func(t *testing.T) {
			mgr, client := clipboardServer(t, nil, nil)
			local := t.TempDir()
			request := ClipboardTransfer{Move: true, FromRemote: remote}
			if remote {
				putRemote(t, client, "/source/文件", "source")
				request.Paths = []string{"/source/文件"}
				request.Destination = local
				putLocal(t, filepath.Join(local, "文件"), "old")
			} else {
				source := filepath.Join(local, "文件")
				putLocal(t, source, "source")
				request.Paths = []string{source}
				request.Destination = "/destination"
				putRemote(t, client, "/destination/文件", "old")
			}
			conflicts, err := mgr.ClipboardConflicts("s", request)
			if err != nil || len(conflicts) != 1 {
				t.Fatalf("preflight=%v %v", conflicts, err)
			}
			if err := mgr.TransferClipboard(context.Background(), "s", request); !errors.Is(err, os.ErrExist) {
				t.Fatalf("unconfirmed overwrite=%v", err)
			}
			if remote {
				if getRemote(t, client, request.Paths[0]) != "source" || getLocal(t, filepath.Join(local, "文件")) != "old" {
					t.Fatal("skip changed data")
				}
			} else {
				if getLocal(t, request.Paths[0]) != "source" || getRemote(t, client, "/destination/文件") != "old" {
					t.Fatal("skip changed data")
				}
			}
			request.Overwrite = true
			if err := mgr.TransferClipboard(context.Background(), "s", request); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type clipboardWriterHook struct {
	base pkgsftp.FileWriter
	hook func(*pkgsftp.Request) error
}

func (h clipboardWriterHook) Filewrite(r *pkgsftp.Request) (io.WriterAt, error) {
	if err := h.hook(r); err != nil {
		return nil, err
	}
	return h.base.Filewrite(r)
}

type clipboardCmdHook struct {
	base pkgsftp.FileCmder
	hook func(*pkgsftp.Request) error
}

func (h clipboardCmdHook) Filecmd(r *pkgsftp.Request) error {
	if err := h.hook(r); err != nil {
		return err
	}
	return h.base.Filecmd(r)
}

func TestClipboardPartialDirectoryFailureKeepsWholeSourceAndOldTarget(t *testing.T) {
	mgr, client := clipboardServer(t, func(h *pkgsftp.Handlers) {
		h.FilePut = clipboardWriterHook{base: h.FilePut, hook: func(r *pkgsftp.Request) error {
			if strings.Contains(r.Filepath, ".vela-paste-") && strings.HasSuffix(r.Filepath, "b.txt") {
				return os.ErrPermission
			}
			return nil
		}}
	}, nil)
	root := t.TempDir()
	source := filepath.Join(root, "资料")
	putLocal(t, filepath.Join(source, "a.txt"), "a")
	putLocal(t, filepath.Join(source, "b.txt"), "b")
	putRemote(t, client, "/destination/资料/old.txt", "old")
	err := mgr.TransferClipboard(context.Background(), "s", ClipboardTransfer{Paths: []string{source}, Destination: "/destination", Move: true, Overwrite: true})
	if err == nil {
		t.Fatal("partial directory should fail")
	}
	if getLocal(t, filepath.Join(source, "a.txt")) != "a" || getLocal(t, filepath.Join(source, "b.txt")) != "b" || getRemote(t, client, "/destination/资料/old.txt") != "old" {
		t.Fatal("partial failure removed data")
	}
	if _, err := client.Stat("/destination/资料/a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial target installed: %v", err)
	}
}

func TestClipboardWaitsForCompletionAndCancellationKeepsSource(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	mgr, client := clipboardServer(t, func(h *pkgsftp.Handlers) {
		h.FilePut = clipboardWriterHook{base: h.FilePut, hook: func(r *pkgsftp.Request) error {
			if strings.Contains(r.Filepath, ".vela-paste-") {
				once.Do(func() { close(entered); <-release })
			}
			return nil
		}}
	}, nil)
	if err := client.MkdirAll("/destination"); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "data.txt")
	putLocal(t, source, "data")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- mgr.TransferClipboard(ctx, "s", ClipboardTransfer{Paths: []string{source}, Destination: "/destination", Move: true})
	}()
	<-entered
	select {
	case err := <-done:
		t.Fatalf("returned before transfer finished: %v", err)
	default:
	}
	if getLocal(t, source) != "data" {
		t.Fatal("source deleted on enqueue")
	}
	cancel()
	close(release)
	if err := <-done; err == nil {
		t.Fatal("cancellation returned success")
	}
	if getLocal(t, source) != "data" {
		t.Fatal("cancel deleted source")
	}
}

func TestClipboardLateTrackerCancellationKeepsCutSource(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "interrupt"}[interrupted], func(t *testing.T) {
			var mgr *Manager
			mgr, client := clipboardServer(t, nil, func(p transfer.ProgressData) {
				if p.Done && p.Error == "" {
					if interrupted {
						mgr.transfers.InterruptSession("s")
					} else {
						_ = mgr.transfers.Cancel(p.ID)
					}
				}
			})
			if err := client.MkdirAll("/destination"); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(t.TempDir(), "data")
			putLocal(t, source, "data")
			err := mgr.TransferClipboard(context.Background(), "s", ClipboardTransfer{Paths: []string{source}, Destination: "/destination", Move: true})
			if err == nil || getLocal(t, source) != "data" {
				t.Fatalf("late cancellation err=%v", err)
			}
		})
	}
}

func TestClipboardSourceChangedAfterTransferKeepsCutSource(t *testing.T) {
	source := filepath.Join(t.TempDir(), "data")
	putLocal(t, source, "data")
	var changed atomic.Bool
	mgr, client := clipboardServer(t, nil, func(p transfer.ProgressData) {
		if p.Done && p.Error == "" && changed.CompareAndSwap(false, true) {
			_ = os.WriteFile(source, []byte("edit"), 0600)
		}
	})
	if err := client.MkdirAll("/destination"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.TransferClipboard(context.Background(), "s", ClipboardTransfer{Paths: []string{source}, Destination: "/destination", Move: true}); err == nil {
		t.Fatal("changed source accepted")
	}
	if getLocal(t, source) != "edit" {
		t.Fatal("new source contents deleted")
	}
}

func TestClipboardCommitAndRollbackFailureRetainsPreviousTarget(t *testing.T) {
	var completion transfer.ProgressData
	mgr, client := clipboardServer(t, func(h *pkgsftp.Handlers) {
		h.FileCmd = clipboardCmdHook{base: h.FileCmd, hook: func(r *pkgsftp.Request) error {
			if r.Method == "Rename" && strings.Contains(r.Filepath, ".vela-paste-") {
				return os.ErrPermission
			}
			return nil
		}}
	}, func(p transfer.ProgressData) {
		if p.Done {
			completion = p
		}
	})
	putRemote(t, client, "/destination/data", "old")
	source := filepath.Join(t.TempDir(), "data")
	putLocal(t, source, "new")
	err := mgr.TransferClipboard(context.Background(), "s", ClipboardTransfer{Paths: []string{source}, Destination: "/destination", Move: true, Overwrite: true})
	if err == nil || completion.Error == "" {
		t.Fatalf("commit failure reported success: %v %+v", err, completion)
	}
	if getLocal(t, source) != "new" {
		t.Fatal("failed cut removed source")
	}
	entries, err := client.ReadDir("/destination")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".vela-paste-") {
			if getRemote(t, client, path.Join("/destination", entry.Name(), "previous")) != "old" {
				t.Fatal("lost previous target")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("rollback backup was cleaned up")
	}
}

func TestRemotePasteAliasAndNestedGuards(t *testing.T) {
	mgr, client := clipboardServer(t, nil, nil)
	putRemote(t, client, "/source/folder/data", "data")
	if err := client.MkdirAll("/safe"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		sources []string
		dest    string
	}{{[]string{"/source/folder"}, "/source"}, {[]string{"/source/folder"}, "/source/folder"}, {[]string{"/source/folder/data"}, "/source/folder"}, {[]string{"/source/folder", "/source/folder/data"}, "/source"}} {
		if _, err := mgr.RemotePasteConflicts("s", test.dest, test.sources); err == nil {
			t.Errorf("unsafe paste accepted: %+v", test)
		}
	}
	if err := client.Symlink("/source", "/alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RemotePasteConflicts("s", "/alias", []string{"/source/folder"}); err == nil {
		t.Fatal("alias paste accepted")
	}
	if _, err := mgr.RemotePasteConflicts("s", "/safe", []string{"/source/folder"}); err != nil {
		t.Fatal(err)
	}
	if getRemote(t, client, "/source/folder/data") != "data" {
		t.Fatal("guard modified source")
	}
}
