package sftpui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/ui/app"
)

func TestSFTPDeleteShortcutsUseExistingConfirmation(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, chord := range []struct {
			name string
			key  gui.KeyCode
			mods gui.Modifier
		}{{"ctrl-d", gui.KeyD, gui.ModCtrl}, {"delete", gui.KeyDelete, 0}} {
			t.Run(fmt.Sprintf("%t/%s", remote, chord.name), func(t *testing.T) {
				w, s, ctrl := newSFTPShortcutWindow(t)
				// Only confirmation is exercised for remote files: the fixture
				// has no SSH client and never approves a remote deletion.
				ctrl.SetSFTP(&sftp.Manager{})
				leaf := "sftp-l-1"
				if remote {
					leaf = "sftp-r-1"
				}
				clickSFTPRow(t, w, leaf, 0)
				selected := len(s.LocalPaths()) + len(s.RemotePaths())
				sftpTestKey(w, chord.key, chord.mods)
				if !w.DialogIsVisible() {
					t.Fatal("delete skipped existing confirmation")
				}
				focus := w.FocusID()
				w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: chord.key, Modifiers: chord.mods, KeyRepeat: true})
				if w.FocusID() != focus {
					t.Fatal("held delete replaced the confirmation")
				}
				sftpTestKey(w, gui.KeyEnter, 0)
				if w.DialogIsVisible() || s.ClipBusy || len(s.LocalPaths())+len(s.RemotePaths()) != selected {
					t.Fatal("default confirmation did not cancel safely")
				}
				clickSFTPRow(t, w, leaf, 0)
				sftpTestKey(w, chord.key, chord.mods)
				sftpTestKey(w, gui.KeyEscape, 0)
				if w.DialogIsVisible() {
					t.Fatal("Escape did not cancel delete")
				}
			})
		}
	}
}

func TestSFTPKeyboardDeletionRequiresExplicitYes(t *testing.T) {
	for _, key := range []gui.KeyCode{gui.KeyD, gui.KeyDelete} {
		t.Run(fmt.Sprint(key), func(t *testing.T) {
			w, s, _ := newSFTPShortcutWindow(t)
			root := t.TempDir()
			file := filepath.Join(root, "待删除.txt")
			if err := os.WriteFile(file, []byte("keep until confirmed"), 0600); err != nil {
				t.Fatal(err)
			}
			s.LocalDir, s.LocalInput = root, root
			s.LocalEntries = []localfs.Entry{{Name: filepath.Base(file), Path: file}}
			w.TestRender(nil)
			clickSFTPRow(t, w, "sftp-l-0", 0)
			mods := gui.Modifier(0)
			if key == gui.KeyD {
				mods = gui.ModCtrl
			}
			sftpTestKey(w, key, mods)
			if _, err := os.Stat(file); err != nil {
				t.Fatalf("deleted before confirmation: %v", err)
			}
			sftpTestKey(w, gui.KeyEnter, 0) // The existing dialog defaults to No.
			if _, err := os.Stat(file); err != nil {
				t.Fatalf("default No deleted source: %v", err)
			}
			clickSFTPBlank(t, w, false, gui.MouseLeft)
			sftpTestKey(w, key, mods)
			if !w.DialogIsVisible() {
				t.Fatal("second delete did not reopen confirmation")
			}
			// Confirm by clicking Yes; keyboard Enter without a focus change
			// was already checked above to keep the safe No default.
			if err := w.TestClick(gui.ScopeIDN(w.FocusID(), "", 1)); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				w.TestStep(0)
				if _, err := os.Stat(file); os.IsNotExist(err) && !w.DialogIsVisible() && !s.ClipBusy {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("explicit Yes did not finish deletion")
		})
	}
}

func TestSFTPDeleteShortcutsRespectFocusModifiersAndGlobalCommands(t *testing.T) {
	w, s, _ := newSFTPShortcutWindow(t)
	clickSFTPBlank(t, w, false, gui.MouseLeft)
	sftpTestKey(w, gui.KeyD, gui.ModCtrl)
	sftpTestKey(w, gui.KeyDelete, 0)
	if w.DialogIsVisible() {
		t.Fatal("empty selection opened delete confirmation")
	}
	clickSFTPRow(t, w, "sftp-l-0", 0)
	for _, mods := range []gui.Modifier{gui.ModCtrl | gui.ModShift, gui.ModCtrl | gui.ModAlt, gui.ModCtrl | gui.ModSuper, gui.ModCtrl | gui.ModAltGr} {
		sftpTestKey(w, gui.KeyD, mods)
		if w.DialogIsVisible() {
			t.Fatalf("unexpected Ctrl+D modifiers %v", mods)
		}
	}
	for _, mods := range []gui.Modifier{gui.ModShift, gui.ModCtrl, gui.ModAlt, gui.ModSuper, gui.ModAltGr} {
		sftpTestKey(w, gui.KeyDelete, mods)
		if w.DialogIsVisible() {
			t.Fatalf("unexpected Delete modifiers %v", mods)
		}
	}
	for _, chord := range []gui.Shortcut{{Key: gui.KeyD, Modifiers: gui.ModCtrl}, {Key: gui.KeyDelete}} {
		calls := 0
		if err := w.RegisterCommand(gui.Command{ID: "custom-delete-global", Shortcut: chord, Global: true, Execute: func(*gui.Event, *gui.Window) { calls++ }}); err != nil {
			t.Fatal(err)
		}
		sftpTestKey(w, chord.Key, chord.Modifiers)
		w.UnregisterCommand("custom-delete-global")
		if calls != 1 || w.DialogIsVisible() {
			t.Fatal("file delete stole global command")
		}
	}
	s.DragTargetPane = "local"
	sftpTestKey(w, gui.KeyD, gui.ModCtrl)
	sftpTestKey(w, gui.KeyDelete, 0)
	s.DragTargetPane = ""
	if w.DialogIsVisible() {
		t.Fatal("file delete ran during drag")
	}
	for _, remote := range []bool{false, true} {
		leaf := "sftp-local-path"
		if remote {
			leaf = "sftp-remote-path"
		}
		ids := w.ResolveID(leaf)
		if len(ids) != 1 {
			t.Fatalf("input IDs=%v", ids)
		}
		if err := w.TestFocus(ids[0]); err != nil {
			t.Fatal(err)
		}
		sftpTestKey(w, gui.KeyD, gui.ModCtrl)
		sftpTestKey(w, gui.KeyA, gui.ModCtrl)
		sftpTestKey(w, gui.KeyDelete, 0)
		if w.DialogIsVisible() || len(s.LocalPaths()) != 1 {
			t.Fatal("input editing triggered file deletion")
		}
	}
}

func TestSFTPContextMenusShowImplementedFileShortcuts(t *testing.T) {
	previous := i18n.Language()
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	for _, language := range []string{"en", "zh-CN", "zh-TW"} {
		i18n.SetLanguage(language)
		w, s, ctrl := newSFTPShortcutWindow(t)
		ctrl.SFTPCopyLocal(w, "session", []string{"/local/alpha.txt"})
		tab := &gui.State[app.State](w).Tabs[0]
		for name, menu := range map[string]gui.ContextMenuCfg{
			"local-row":    localItemMenu(ctrl, tab, s, s.LocalEntries[0]),
			"remote-row":   remoteItemMenu(ctrl, tab, s, s.RemoteEntries[0]),
			"local-blank":  localBlankMenu(ctrl, tab, s),
			"remote-blank": remoteBlankMenu(ctrl, tab, s),
		} {
			for _, item := range menu.Items {
				want := map[string]string{"copy": "Ctrl+C", "cut": "Ctrl+X", "paste": "Ctrl+V", "delete": "Ctrl+D"}[item.ID]
				if want != "" && !strings.HasSuffix(item.Text, " ("+want+")") {
					t.Errorf("%s/%s/%s text=%q want %s", language, name, item.ID, item.Text, want)
				}
				if item.ID == "delete" && strings.Contains(item.Text, "Delete") && language != "en" {
					t.Errorf("delete menu displayed alternative key: %q", item.Text)
				}
			}
		}
	}
}
