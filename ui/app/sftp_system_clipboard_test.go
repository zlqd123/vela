package app

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/filedrag"
)

// This fake is private to each test: normal controller tests never replace the
// user's real Windows clipboard. Native interop is covered separately by Shell.
type testFileClipboard struct {
	snapshot  filedrag.ClipboardSnapshot
	offers    []filedrag.ClipboardOffer
	completed []filedrag.ClipboardSnapshot
	cleared   []filedrag.ClipboardSnapshot
	readErr   error
}

func (f *testFileClipboard) Read() (filedrag.ClipboardSnapshot, error) {
	s := f.snapshot
	s.Paths = append([]string(nil), s.Paths...)
	return s, f.readErr
}
func (f *testFileClipboard) Publish(o filedrag.ClipboardOffer) (filedrag.ClipboardSnapshot, error) {
	if o.ExpectedSequence != nil && *o.ExpectedSequence != f.snapshot.Sequence {
		return filedrag.ClipboardSnapshot{}, filedrag.ErrClipboardChanged
	}
	f.offers = append(f.offers, o)
	f.snapshot = filedrag.ClipboardSnapshot{Paths: append([]string(nil), o.Paths...), Move: o.Move, Token: o.Token, Sequence: f.snapshot.Sequence + 1}
	return f.Read()
}
func (f *testFileClipboard) Complete(s filedrag.ClipboardSnapshot, _ filedrag.Effect) error {
	f.completed = append(f.completed, s)
	return f.Clear(s)
}
func (f *testFileClipboard) Clear(s filedrag.ClipboardSnapshot) error {
	f.cleared = append(f.cleared, s)
	if f.snapshot.Sequence == s.Sequence && f.snapshot.Token == s.Token {
		f.snapshot = filedrag.ClipboardSnapshot{Sequence: s.Sequence + 1}
	}
	return nil
}
func (*testFileClipboard) Close() error { return nil }

func newSystemClipboardWindow(t *testing.T, clipboard *testFileClipboard, destination string) (*gui.Window, *SFTPState, *Controller) {
	t.Helper()
	s := newSFTPState("session", destination)
	s.Status, s.LocalDir, s.RemoteDir = SFTPReady, destination, "/remote"
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 600, Height: 400, State: &State{SFTP: map[string]*SFTPState{"session": s}}})
	c := NewController(nil, nil, nil)
	c.fileClipboard = clipboard
	return w, s, c
}

func waitClipboardOperation(t *testing.T, w *gui.Window, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		w.TestStep(0)
		if done() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("clipboard operation did not finish")
}

func TestSystemFileClipboardPastesExternalUnicodeFilesAndDirectories(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "cut"}[move], func(t *testing.T) {
			source, destination := t.TempDir(), t.TempDir()
			file, directory := filepath.Join(source, "中文文件.txt"), filepath.Join(source, "目录")
			if err := os.WriteFile(file, []byte("中文内容"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "nested.txt"), []byte("nested"), 0600); err != nil {
				t.Fatal(err)
			}
			clipboard := &testFileClipboard{snapshot: filedrag.ClipboardSnapshot{Paths: []string{file, directory}, Move: move, Sequence: 19}}
			w, s, c := newSystemClipboardWindow(t, clipboard, destination)
			if s.HasClipboard() || !c.SFTPCanPaste(s) {
				t.Fatal("external clipboard must offer Paste with empty pane clipboard")
			}
			c.SFTPPasteLocal(w, "session")
			waitClipboardOperation(t, w, func() bool { return !s.ClipBusy && s.LocalSeq > 0 })
			for path, want := range map[string]string{"中文文件.txt": "中文内容", filepath.Join("目录", "nested.txt"): "nested"} {
				got, err := os.ReadFile(filepath.Join(destination, path))
				if err != nil || string(got) != want {
					t.Fatalf("%s: %q %v", path, got, err)
				}
			}
			for _, path := range []string{file, directory} {
				_, err := os.Lstat(path)
				if move != errors.Is(err, os.ErrNotExist) {
					t.Fatalf("move=%v source=%s err=%v", move, path, err)
				}
			}
			if move && (len(clipboard.completed) != 1 || clipboard.completed[0].Sequence != 19 || s.HasClipboard()) {
				t.Fatal("successful cut not acknowledged/consumed")
			}
			if !move && (len(clipboard.completed) != 0 || !s.HasClipboard()) {
				t.Fatal("copy consumed clipboard")
			}
		})
	}
}

func TestSystemFileClipboardTextReplacementAndReadFailureNeverUseStaleFiles(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "unavailable"}[fail], func(t *testing.T) {
			clipboard := &testFileClipboard{}
			w, s, c := newSystemClipboardWindow(t, clipboard, t.TempDir())
			c.SFTPCopyLocal(w, "session", []string{filepath.Join(t.TempDir(), "old.txt")})
			clipboard.snapshot = filedrag.ClipboardSnapshot{Sequence: clipboard.snapshot.Sequence + 1}
			if fail {
				clipboard.readErr = errors.New("clipboard unavailable")
			}
			c.SFTPPasteLocal(w, "session")
			if s.ClipBusy || s.LocalSeq != 0 || len(clipboard.completed) != 0 {
				t.Fatal("stale clipboard started a transfer")
			}
			if !fail && s.HasClipboard() {
				t.Fatal("text replacement left stale file clipboard")
			}
		})
	}
}

func TestSystemFileClipboardPublishesLocalCopyAndCutWithoutLosingPaneSource(t *testing.T) {
	clipboard := &testFileClipboard{}
	w, s, c := newSystemClipboardWindow(t, clipboard, t.TempDir())
	paths := []string{filepath.Join(t.TempDir(), "中文.txt")}
	for _, move := range []bool{false, true} {
		if move {
			c.SFTPCutLocal(w, "session", paths)
		} else {
			c.SFTPCopyLocal(w, "session", paths)
		}
		if len(clipboard.snapshot.Token) == 0 || clipboard.snapshot.Move != move || !reflect.DeepEqual(clipboard.snapshot.Paths, paths) {
			t.Fatalf("publication=%+v", clipboard.snapshot)
		}
		seq := s.ClipSeq
		if !c.loadSFTPFileClipboard(w, "session") || s.ClipSeq != seq || s.clipSystem != nil {
			t.Fatal("own publication lost direct pane clipboard")
		}
	}
	paths[0] = "changed"
	if clipboard.snapshot.Paths[0] == "changed" || s.ClipPaths[0] == "changed" {
		t.Fatal("clipboard aliases caller slice")
	}
}

func TestSystemFileClipboardOldCutCannotClearNewCopy(t *testing.T) {
	clipboard := &testFileClipboard{}
	w, s, c := newSystemClipboardWindow(t, clipboard, t.TempDir())
	c.SFTPCutLocal(w, "session", []string{filepath.Join(t.TempDir(), "old.txt")})
	finish := c.sftpClipboardCutCompletion("session", s)
	old := clipboard.snapshot
	c.SFTPCopyLocal(w, "session", []string{filepath.Join(t.TempDir(), "new.txt")})
	newer := clipboard.snapshot
	finish()
	if !reflect.DeepEqual(clipboard.snapshot, newer) || c.fileOffer == nil || c.fileOffer.token != newer.Token {
		t.Fatal("old cut cleared new clipboard")
	}
	if len(clipboard.cleared) != 1 || clipboard.cleared[0].Sequence != old.Sequence {
		t.Fatal("cut completion did not use captured publication")
	}
}

func TestSystemFileClipboardRemotePasteImportsExternalFilesBeforeDispatch(t *testing.T) {
	paths := []string{filepath.Join(t.TempDir(), "upload.txt")}
	clipboard := &testFileClipboard{snapshot: filedrag.ClipboardSnapshot{Paths: paths, Move: true, Sequence: 71}}
	w, s, c := newSystemClipboardWindow(t, clipboard, t.TempDir())
	c.SFTPPasteRemote(w, "session") // No live SSH manager in a headless UI fixture.
	if !s.HasClipboard() || s.ClipRemote || s.ClipOp != clipCut || !reflect.DeepEqual(s.ClipPaths, paths) || s.clipSystem == nil || s.clipSystem.Sequence != 71 {
		t.Fatalf("remote paste did not select external local files: %+v", s)
	}
	if len(clipboard.completed) != 0 {
		t.Fatal("missing remote transfer acknowledged cut")
	}
}

func TestSystemFileClipboardOverwriteCancelRetainsExternalCut(t *testing.T) {
	source, destination := t.TempDir(), t.TempDir()
	path := filepath.Join(source, "existing.txt")
	if err := os.WriteFile(path, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "existing.txt"), []byte("destination"), 0600); err != nil {
		t.Fatal(err)
	}
	clipboard := &testFileClipboard{snapshot: filedrag.ClipboardSnapshot{Paths: []string{path}, Move: true, Sequence: 8}}
	w, s, c := newSystemClipboardWindow(t, clipboard, destination)
	c.SFTPPasteLocal(w, "session")
	waitClipboardOperation(t, w, w.DialogIsVisible)
	w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: gui.KeyEscape})
	w.TestStep(0)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("overwrite cancellation removed cut source", err)
	}
	if len(clipboard.completed) != 0 || clipboard.snapshot.Sequence != 8 || !s.HasClipboard() {
		t.Fatal("overwrite cancellation consumed clipboard")
	}
}

func TestSystemFileClipboardExternalMoveConsumesOnlyItsPublication(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "consume", true: "keep-new-copy"}[replace], func(t *testing.T) {
			clipboard := &testFileClipboard{}
			root := t.TempDir()
			w, s, c := newSystemClipboardWindow(t, clipboard, root)
			file := filepath.Join(root, "moved.txt")
			if err := os.WriteFile(file, []byte("moved"), 0600); err != nil {
				t.Fatal(err)
			}
			c.SFTPCutLocal(w, "session", []string{file})
			callback := clipboard.offers[0].OnMove
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if replace {
				c.SFTPCopyLocal(w, "session", []string{filepath.Join(root, "new.txt")})
			}
			newer := clipboard.snapshot
			callback()
			waitClipboardOperation(t, w, func() bool { return s.LocalSeq > 0 })
			if replace {
				if !reflect.DeepEqual(clipboard.snapshot, newer) || !s.HasClipboard() {
					t.Fatal("external old cut cleared newer copy")
				}
			} else if s.HasClipboard() || len(clipboard.snapshot.Paths) != 0 {
				t.Fatal("completed external cut left consumed file paths")
			}
		})
	}
}
