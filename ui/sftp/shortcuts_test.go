package sftpui

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/ui/app"
)

func newSFTPShortcutWindow(t *testing.T) (*gui.Window, *app.SFTPState, *app.Controller) {
	t.Helper()
	w, s := newSFTPInteractionWindow(t)
	st := gui.State[app.State](w)
	ctrl := app.NewController(nil, nil, nil)
	w.SetView(func(win *gui.Window) gui.View { return View(win, ctrl, &st.Tabs[0]) })
	w.TestRender(nil)
	return w, s, ctrl
}

func sftpTestKey(w *gui.Window, key gui.KeyCode, modifiers gui.Modifier) {
	w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: key, Modifiers: modifiers})
	w.EventFn(&gui.Event{Type: gui.EventKeyUp, KeyCode: key, Modifiers: modifiers})
	w.TestRender(nil)
}

func clickSFTPBlank(t *testing.T, w *gui.Window, remote bool, button gui.MouseButton) {
	t.Helper()
	leaf := "sftp-local-list-blank"
	if remote {
		leaf = "sftp-remote-list-blank"
	}
	shape := testFileLayout(t, w, leaf).Shape
	x, y := shape.X+shape.Width/2, shape.Y+shape.Height/2
	w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: button, MouseX: x, MouseY: y})
	w.EventFn(&gui.Event{Type: gui.EventMouseUp, MouseButton: button, MouseX: x, MouseY: y})
	w.TestRender(nil)
}

func TestSFTPFileShortcutsUseClickedPaneAndSelection(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			w, s, _ := newSFTPShortcutWindow(t)
			leaf := "sftp-l-1"
			want := []string{"/local/beta.txt"}
			if remote {
				leaf = "sftp-r-1"
				want = []string{"/remote/beta.txt"}
			}
			clickSFTPRow(t, w, leaf, 0)
			sftpTestKey(w, gui.KeyC, gui.ModCtrl)
			if !s.HasClipboard() || s.ClipRemote != remote || !reflect.DeepEqual(s.ClipPaths, want) {
				t.Fatalf("copy clipboard=%v remote=%v, want %v remote=%v", s.ClipPaths, s.ClipRemote, want, remote)
			}
			copyOp, seq := s.ClipOp, s.ClipSeq
			sftpTestKey(w, gui.KeyX, gui.ModCtrl)
			if s.ClipOp == copyOp || s.ClipSeq != seq+1 || !reflect.DeepEqual(s.ClipPaths, want) {
				t.Fatal("Ctrl+X did not replace Copy with Cut for the selected row")
			}
			sftpTestKey(w, gui.KeyA, gui.ModCtrl)
			if remote && (len(s.RemotePaths()) != 3 || len(s.LocalPaths()) != 0) {
				t.Fatalf("remote select all: local=%v remote=%v", s.LocalPaths(), s.RemotePaths())
			}
			if !remote && (len(s.LocalPaths()) != 3 || len(s.RemotePaths()) != 0) {
				t.Fatalf("local select all: local=%v remote=%v", s.LocalPaths(), s.RemotePaths())
			}
			sftpTestKey(w, gui.KeyC, gui.ModCtrl)
			if len(s.ClipPaths) != 3 || s.ClipOp != copyOp {
				t.Fatal("Ctrl+C did not copy the full selection")
			}
		})
	}
}

func TestSFTPShortcutsLeavePathInputEditingAlone(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			w, s, _ := newSFTPShortcutWindow(t)
			clipboard := ""
			w.SetClipboardFn(func(text string) { clipboard = text })
			w.SetClipboardGetFn(func() string { return clipboard })
			leaf, original := "sftp-local-path", s.LocalInput
			if remote {
				leaf, original = "sftp-remote-path", s.RemoteInput
			}
			ids := w.ResolveID(leaf)
			if len(ids) != 1 {
				t.Fatalf("input IDs=%v", ids)
			}
			if err := w.TestFocus(ids[0]); err != nil {
				t.Fatal(err)
			}
			sftpTestKey(w, gui.KeyA, gui.ModCtrl)
			sftpTestKey(w, gui.KeyC, gui.ModCtrl)
			if clipboard != original {
				t.Fatalf("input copy=%q, want %q", clipboard, original)
			}
			sftpTestKey(w, gui.KeyX, gui.ModCtrl)
			input := s.LocalInput
			if remote {
				input = s.RemoteInput
			}
			if input != "" {
				t.Fatalf("input cut=%q, want empty", input)
			}
			sftpTestKey(w, gui.KeyV, gui.ModCtrl)
			input = s.LocalInput
			if remote {
				input = s.RemoteInput
			}
			if input != original || s.HasClipboard() || len(s.LocalPaths())+len(s.RemotePaths()) != 0 {
				t.Fatalf("input paste=%q; file clipboard/selection was changed", input)
			}
			clickSFTPBlank(t, w, !remote, gui.MouseLeft)
			if s.ActiveRemote != !remote || !w.IsFocus(testFileLayout(t, w, app.SFTPPanelID).Shape.ID) {
				t.Fatal("blank click did not return focus to the target file pane")
			}
		})
	}
}

func TestSFTPShortcutsRespectModifiersAndGlobalCommands(t *testing.T) {
	w, s, _ := newSFTPShortcutWindow(t)
	clickSFTPRow(t, w, "sftp-l-0", 0)
	for _, mods := range []gui.Modifier{0, gui.ModCtrl | gui.ModShift, gui.ModCtrl | gui.ModAlt, gui.ModCtrl | gui.ModSuper, gui.ModCtrl | gui.ModAltGr} {
		for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
			sftpTestKey(w, key, mods)
		}
		if len(s.LocalPaths()) != 1 || s.HasClipboard() {
			t.Fatalf("non-file chord modifiers=%v changed selection or clipboard", mods)
		}
	}
	for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
		calls := 0
		if err := w.RegisterCommand(gui.Command{ID: "custom-global", Shortcut: gui.Shortcut{Key: key, Modifiers: gui.ModCtrl}, Global: true,
			Execute: func(*gui.Event, *gui.Window) { calls++ }}); err != nil {
			t.Fatal(err)
		}
		sftpTestKey(w, key, gui.ModCtrl)
		w.UnregisterCommand("custom-global")
		if calls != 1 || len(s.LocalPaths()) != 1 || s.HasClipboard() {
			t.Fatalf("global key=%v calls=%d; SFTP stole the global command", key, calls)
		}
	}
}

func TestSFTPShortcutsIgnoreDialogMenuDragAndNoSelection(t *testing.T) {
	w, s, _ := newSFTPShortcutWindow(t)
	clickSFTPBlank(t, w, false, gui.MouseLeft)
	for _, key := range []gui.KeyCode{gui.KeyC, gui.KeyX, gui.KeyV} {
		sftpTestKey(w, key, gui.ModCtrl)
	}
	if s.HasClipboard() || s.ClipBusy {
		t.Fatal("empty selection/clipboard started a file operation")
	}
	clickSFTPRow(t, w, "sftp-l-0", 0)
	s.DragTargetPane = "local"
	for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
		sftpTestKey(w, key, gui.ModCtrl)
	}
	s.DragTargetPane = ""
	if len(s.LocalPaths()) != 1 || s.HasClipboard() {
		t.Fatal("shortcut ran during a drag")
	}
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogConfirm, Title: "Confirm", Body: "Keep dialog keyboard focus"})
	w.TestRender(nil)
	for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
		sftpTestKey(w, key, gui.ModCtrl)
	}
	if len(s.LocalPaths()) != 1 || s.HasClipboard() {
		t.Fatal("file shortcut ran behind a dialog")
	}
	w.DialogDismiss()
	w.TestRender(nil)
	clickSFTPBlank(t, w, true, gui.MouseRight)
	if !s.ActiveRemote || w.FocusID() == testFileLayout(t, w, app.SFTPPanelID).Shape.ID {
		t.Fatal("blank right-click did not activate remote pane and open its menu")
	}
	for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
		sftpTestKey(w, key, gui.ModCtrl)
	}
	if len(s.RemotePaths()) != 0 || s.HasClipboard() {
		t.Fatal("file shortcut ran while context menu owned focus")
	}
	sftpTestKey(w, gui.KeyEscape, 0)
	if !w.IsFocus(testFileLayout(t, w, app.SFTPPanelID).Shape.ID) {
		t.Fatal("context menu did not restore file-list focus")
	}
	sftpTestKey(w, gui.KeyA, gui.ModCtrl)
	if len(s.RemotePaths()) != 3 {
		t.Fatal("Ctrl+A did not use pane activated by blank right-click")
	}
}

func TestSFTPShortcutsIgnoreKeyRepeat(t *testing.T) {
	w, s, _ := newSFTPShortcutWindow(t)
	clickSFTPRow(t, w, "sftp-l-0", 0)
	sftpTestKey(w, gui.KeyC, gui.ModCtrl)
	seq := s.ClipSeq
	for _, key := range []gui.KeyCode{gui.KeyA, gui.KeyC, gui.KeyX, gui.KeyV} {
		w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: key, Modifiers: gui.ModCtrl, KeyRepeat: true})
	}
	if s.ClipBusy || s.ClipSeq != seq || len(s.LocalPaths()) != 1 {
		t.Fatal("held shortcut repeated selection, clipboard or paste operation")
	}
}

func TestSFTPKeyboardCopyAndCutActuallyPasteLocalFiles(t *testing.T) {
	for _, cut := range []bool{false, true} {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			w, s, _ := newSFTPShortcutWindow(t)
			root := t.TempDir()
			source, destination := filepath.Join(root, "source"), filepath.Join(root, "destination")
			if err := os.MkdirAll(source, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(destination, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(source, "中文文件.txt")
			if err := os.WriteFile(file, []byte("keyboard clipboard bytes"), 0600); err != nil {
				t.Fatal(err)
			}
			s.LocalDir, s.LocalInput = source, source
			s.LocalEntries = []localfs.Entry{{Name: filepath.Base(file), Path: file}}
			w.TestRender(nil)
			clickSFTPRow(t, w, "sftp-l-0", 0)
			key := gui.KeyC
			if cut {
				key = gui.KeyX
			}
			sftpTestKey(w, key, gui.ModCtrl)
			if _, err := os.Stat(file); err != nil {
				t.Fatalf("copy/cut removed source before paste: %v", err)
			}
			s.LocalDir, s.LocalInput = destination, destination
			s.LocalEntries, s.LocalSelected = nil, map[string]bool{}
			w.TestRender(nil)
			clickSFTPBlank(t, w, false, gui.MouseLeft)
			sftpTestKey(w, gui.KeyV, gui.ModCtrl)
			deadline := time.Now().Add(5 * time.Second)
			for s.ClipBusy || len(s.LocalEntries) != 1 || s.LocalNav != "" {
				if time.Now().After(deadline) {
					t.Fatal("keyboard paste did not complete and refresh")
				}
				time.Sleep(time.Millisecond)
				w.TestStep(0)
				w.TestRender(nil)
			}
			data, err := os.ReadFile(filepath.Join(destination, filepath.Base(file)))
			if err != nil || string(data) != "keyboard clipboard bytes" {
				t.Fatalf("destination bytes=%q err=%v", data, err)
			}
			_, err = os.Stat(file)
			if cut && !os.IsNotExist(err) {
				t.Fatalf("successful cut retained source: %v", err)
			}
			if !cut && err != nil {
				t.Fatalf("copy did not retain source: %v", err)
			}
			if s.HasClipboard() == cut {
				t.Fatal("copy/cut clipboard consumption is wrong")
			}
		})
	}
}

func TestSFTPShortcutSelectionPreview(t *testing.T) {
	previous := i18n.Language()
	i18n.SetLanguage(i18n.LangZhCN)
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	w, s, _ := newSFTPShortcutWindow(t)
	clickSFTPRow(t, w, "sftp-r-0", 0)
	sftpTestKey(w, gui.KeyA, gui.ModCtrl)
	sftpTestKey(w, gui.KeyC, gui.ModCtrl)
	png := os.Getenv("VELA_SFTP_SHORTCUT_PREVIEW")
	if png == "" {
		png = filepath.Join(t.TempDir(), "sftp-shortcuts.png")
	}
	if err := soft.RenderToPNG(w, 2, png); err != nil {
		t.Fatal(err)
	}
	left := testFileLayout(t, w, paneID(false)).Shape
	right := testFileLayout(t, w, paneID(true)).Shape
	row := testFileLayout(t, w, "sftp-r-0").Shape
	if left.Width != right.Width || left.Height != right.Height || left.Width <= 0 || row.Height != rowHeight || len(s.RemotePaths()) != 3 || len(s.ClipPaths) != 3 {
		t.Fatal("shortcut selection changed the two-pane layout or selection")
	}
	t.Logf("local=(%.1f,%.1f,%.1f,%.1f) remote=(%.1f,%.1f,%.1f,%.1f) row=%.1f selected=%d clipboard=%d preview=%s", left.X, left.Y, left.Width, left.Height, right.X, right.Y, right.Width, right.Height, row.Height, len(s.RemotePaths()), len(s.ClipPaths), png)
}
