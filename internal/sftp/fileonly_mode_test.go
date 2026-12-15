package sftp

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"testing"

	pkgsftp "github.com/pkg/sftp"
)

// InMemHandler intentionally ignores chmod and rejects Setstat on directories.
// Add Unix modes to that filesystem while keeping all test operations on the
// real request server/client protocol, independently of the host OS.
type filesOnlyModeFS struct {
	base          pkgsftp.Handlers
	mu            sync.Mutex
	modes         map[string]os.FileMode
	privateStages int
}

func addFilesOnlyModes(h *pkgsftp.Handlers) {
	fs := &filesOnlyModeFS{base: *h, modes: make(map[string]os.FileMode)}
	h.FileCmd, h.FileList, h.FilePut = fs, fs, fs
}

func (fs *filesOnlyModeFS) mode(name string, fallback os.FileMode) os.FileMode {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if mode, ok := fs.modes[name]; ok {
		return mode
	}
	return fallback
}

func (fs *filesOnlyModeFS) checkParent(name string) error {
	if fs.mode(path.Dir(name), 0755)&0300 != 0300 {
		return os.ErrPermission
	}
	return nil
}

func (fs *filesOnlyModeFS) checkStage(name string) error {
	for name != "/" && name != "." {
		if strings.HasPrefix(path.Base(name), ".vela-paste-") && fs.mode(name, 0) != 0700 {
			return errors.New("staging was not chmod 0700 before receiving data")
		}
		name = path.Dir(name)
	}
	return nil
}

func (fs *filesOnlyModeFS) Filecmd(r *pkgsftp.Request) error {
	if r.Method == "Setstat" && r.AttrFlags().Permissions {
		if _, err := fs.base.FileList.(pkgsftp.LstatFileLister).Lstat(pkgsftp.NewRequest("Lstat", r.Filepath)); err != nil {
			return err
		}
		mode := unixToFileMode(r.Attributes().Mode)
		fs.mu.Lock()
		fs.modes[r.Filepath] = mode
		if strings.HasPrefix(path.Base(r.Filepath), ".vela-paste-") && mode == 0700 {
			fs.privateStages++
		}
		fs.mu.Unlock()
		return nil
	}
	if err := fs.checkParent(r.Filepath); err != nil {
		return err
	}
	if r.Method == "Rename" {
		if err := fs.checkParent(r.Target); err != nil {
			return err
		}
	}
	if err := fs.base.FileCmd.Filecmd(r); err != nil {
		return err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	switch r.Method {
	case "Mkdir":
		fs.modes[r.Filepath] = 0755
	case "Rename":
		moved := make(map[string]os.FileMode)
		for name, mode := range fs.modes {
			if name == r.Filepath || strings.HasPrefix(name, r.Filepath+"/") {
				moved[r.Target+strings.TrimPrefix(name, r.Filepath)] = mode
				delete(fs.modes, name)
			}
		}
		for name, mode := range moved {
			fs.modes[name] = mode
		}
	case "Remove", "Rmdir":
		delete(fs.modes, r.Filepath)
	}
	return nil
}

func (fs *filesOnlyModeFS) Filewrite(r *pkgsftp.Request) (io.WriterAt, error) {
	if err := fs.checkParent(r.Filepath); err != nil {
		return nil, err
	}
	if err := fs.checkStage(r.Filepath); err != nil {
		return nil, err
	}
	writer, err := fs.base.FilePut.Filewrite(r)
	if err != nil {
		return nil, err
	}
	fs.mu.Lock()
	if _, ok := fs.modes[r.Filepath]; !ok {
		fs.modes[r.Filepath] = 0644
	}
	fs.mu.Unlock()
	return filesOnlyModeWriter{WriterAt: writer, fs: fs, name: r.Filepath}, nil
}

type filesOnlyModeWriter struct {
	io.WriterAt
	fs   *filesOnlyModeFS
	name string
}

func (w filesOnlyModeWriter) WriteAt(data []byte, offset int64) (int, error) {
	if strings.Contains(w.name, "/.vela-paste-") {
		if err := w.fs.checkStage(w.name); err != nil {
			return 0, err
		}
		if w.fs.mode(w.name, 0) != 0600 {
			return 0, errors.New("staged file not chmod 0600 before writing")
		}
	}
	return w.WriterAt.WriteAt(data, offset)
}

func (w filesOnlyModeWriter) Close() error {
	if closer, ok := w.WriterAt.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (fs *filesOnlyModeFS) Filelist(r *pkgsftp.Request) (pkgsftp.ListerAt, error) {
	list, err := fs.base.FileList.Filelist(r)
	return filesOnlyModeList{base: list, fs: fs, name: r.Filepath, listing: r.Method == "List"}, err
}

func (fs *filesOnlyModeFS) Lstat(r *pkgsftp.Request) (pkgsftp.ListerAt, error) {
	list, err := fs.base.FileList.(pkgsftp.LstatFileLister).Lstat(r)
	return filesOnlyModeList{base: list, fs: fs, name: r.Filepath}, err
}

func (fs *filesOnlyModeFS) RealPath(name string) (string, error) {
	if real, ok := fs.base.FileList.(pkgsftp.RealPathFileLister); ok {
		return real.RealPath(name)
	}
	return path.Clean(name), nil
}

func (fs *filesOnlyModeFS) Readlink(name string) (string, error) {
	return fs.base.FileList.(pkgsftp.ReadlinkFileLister).Readlink(name)
}

type filesOnlyModeList struct {
	base    pkgsftp.ListerAt
	fs      *filesOnlyModeFS
	name    string
	listing bool
}

func (l filesOnlyModeList) ListAt(entries []os.FileInfo, offset int64) (int, error) {
	n, err := l.base.ListAt(entries, offset)
	for i := 0; i < n; i++ {
		name := l.name
		if l.listing {
			name = path.Join(name, entries[i].Name())
		}
		mode := l.fs.mode(name, unixToFileMode(fileModeToUnix(entries[i].Mode())))
		entries[i] = filesOnlyModeInfo{FileInfo: entries[i], mode: mode}
	}
	return n, err
}

type filesOnlyModeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i filesOnlyModeInfo) Mode() os.FileMode { return i.FileInfo.Mode()&os.ModeType | i.mode }
func (i filesOnlyModeInfo) Sys() any          { return nil }

func assertRemoteMode(t *testing.T, client *pkgsftp.Client, name string, want os.FileMode) {
	t.Helper()
	info, err := client.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if got := unixToFileMode(fileModeToUnix(info.Mode())); got != want {
		t.Errorf("%s mode=%#o want %#o", name, fileModeToUnix(got), fileModeToUnix(want))
	}
}

func TestFilesOnlyCopyPreservesModesAndPrivateStaging(t *testing.T) {
	var fs *filesOnlyModeFS
	manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) { fs = h.FileCmd.(*filesOnlyModeFS) })
	for name, data := range map[string]string{
		"/source/secret": "private", "/source/executable": "executable", "/source/tree/sub/new": "new",
		"/destination/tree/old-dir/keep": "keep", "/destination/tree/old-file": "old",
	} {
		putRemote(t, client, name, data)
	}
	for name, mode := range map[string]os.FileMode{
		"/source/secret": 0600, "/source/executable": 0751, "/source/tree": 0700, "/source/tree/sub": 0550,
		"/destination/tree": 0550, "/destination/tree/old-dir": 0500,
		"/destination/tree/old-dir/keep": 0400, "/destination/tree/old-file": 0640,
	} {
		if err := client.Chmod(name, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CopyRemotePaths("s", []string{"/source/secret", "/source/executable", "/source/tree"}, "/destination"); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{
		"/destination/secret": 0600, "/destination/executable": 0751,
		"/destination/tree": 0700, "/destination/tree/sub": 0550,
		"/destination/tree/old-dir": 0500, "/destination/tree/old-dir/keep": 0400, "/destination/tree/old-file": 0640,
	} {
		assertRemoteMode(t, client, name, mode)
	}
	if getRemote(t, client, "/destination/tree/old-dir/keep") != "keep" || getRemote(t, client, "/destination/tree/sub/new") != "new" {
		t.Fatal("merged content changed")
	}
	fs.mu.Lock()
	stages := fs.privateStages
	fs.mu.Unlock()
	if stages == 0 {
		t.Fatal("no private staging directory observed")
	}
	assertNoPasteStage(t, client)
}

func TestFilesOnlyReadOnlyStagingCleanupOnCancelOrCommitFailure(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit-failure", true: "cancel-after-mode-restore"}[cancel], func(t *testing.T) {
			var manager *Manager
			manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) {
				h.FileCmd = clipboardCmdHook{base: h.FileCmd, hook: func(r *pkgsftp.Request) error {
					if !strings.Contains(r.Filepath, "/.vela-paste-") {
						return nil
					}
					if cancel && r.Method == "Setstat" && r.AttrFlags().Permissions && unixToFileMode(r.Attributes().Mode) == 0500 {
						manager.CancelRemoteOp("s")
					}
					if !cancel && r.Method == "Rename" && strings.HasSuffix(r.Filepath, "/incoming") {
						return os.ErrPermission
					}
					return nil
				}}
			})
			putRemote(t, client, "/source/tree/new", "new")
			putRemote(t, client, "/destination/tree/old", "old")
			if err := client.Chmod("/source/tree", 0500); err != nil {
				t.Fatal(err)
			}
			if err := client.Chmod("/destination/tree", 0550); err != nil {
				t.Fatal(err)
			}
			err := manager.CopyRemotePaths("s", []string{"/source/tree"}, "/destination")
			if err == nil || cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel=%v error=%v", cancel, err)
			}
			if getRemote(t, client, "/source/tree/new") != "new" || getRemote(t, client, "/destination/tree/old") != "old" {
				t.Fatal("failed paste changed data")
			}
			assertRemoteMode(t, client, "/source/tree", 0500)
			assertRemoteMode(t, client, "/destination/tree", 0550)
			assertNoPasteStage(t, client)
		})
	}
}

func TestFilesOnlyModeFailureNeverInstallsCopy(t *testing.T) {
	for _, failure := range []string{"stage", "restrict-file", "final-file", "final-directory"} {
		t.Run(failure, func(t *testing.T) {
			manager, client := filesOnlyServer(t, func(h *pkgsftp.Handlers) {
				h.FileCmd = clipboardCmdHook{base: h.FileCmd, hook: func(r *pkgsftp.Request) error {
					if r.Method != "Setstat" || !r.AttrFlags().Permissions || !strings.Contains(r.Filepath, "/.vela-paste-") {
						return nil
					}
					mode := unixToFileMode(r.Attributes().Mode)
					if failure == "stage" && strings.HasPrefix(path.Base(r.Filepath), ".vela-paste-") || failure == "restrict-file" && strings.HasSuffix(r.Filepath, "/incoming") && mode == 0600 || failure == "final-file" && mode == 0751 || failure == "final-directory" && mode == 0550 {
						return os.ErrPermission
					}
					return nil
				}}
			})
			source, target := "/source/file", "/destination/file"
			if failure == "final-directory" {
				source, target = "/source/tree", "/destination/tree"
				putRemote(t, client, source+"/child", "new")
			} else {
				putRemote(t, client, source, "new")
			}
			putRemote(t, client, target, "old")
			mode := os.FileMode(0751)
			if failure == "final-directory" {
				mode = 0550
			}
			if err := client.Chmod(source, mode); err != nil {
				t.Fatal(err)
			}
			if err := manager.CopyRemotePaths("s", []string{source}, "/destination"); err == nil {
				t.Fatal("chmod failure committed")
			}
			if getRemote(t, client, target) != "old" {
				t.Fatal("target changed on chmod failure")
			}
			if _, err := client.Lstat(source); err != nil {
				t.Fatal("source lost on chmod failure")
			}
			assertNoPasteStage(t, client)
		})
	}
}
