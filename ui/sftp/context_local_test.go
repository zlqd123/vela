package sftpui

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/ui/app"
)

func menuAction(t *testing.T, items []gui.MenuItemCfg, id string, w *gui.Window) {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			if item.Action == nil {
				t.Fatalf("%s has no action", id)
			}
			item.Action(&item, gui.EventCtx{Window: w})
			return
		}
	}
	t.Fatalf("menu has no %s", id)
}

func TestLocalMenuParityClipboardActionsAndLinuxPermissions(t *testing.T) {
	w, s := newSFTPInteractionWindow(t)
	ctrl, tab := &app.Controller{}, &app.Tab{SessID: "session"}
	s.LocalSelected["/local/alpha.txt"], s.LocalSelected["/local/gamma.txt"] = true, true
	cfg := localItemMenu(ctrl, tab, s, s.LocalEntries[0])
	for _, id := range []string{"edit", "copy", "cut", "compress", "decompress", "upload", "copy_path", "delete", "rename", "deselect", "refresh", "newfile", "newfolder"} {
		found := false
		for _, item := range cfg.Items {
			if item.ID == id {
				found = true
				if item.Action == nil {
					t.Errorf("%s is not executable", id)
				}
			}
		}
		if !found {
			t.Errorf("missing %s", id)
		}
	}
	if menuIDs(cfg.Items)["paste"] {
		t.Fatal("empty clipboard offers Paste")
	}
	menuAction(t, cfg.Items, "copy", w)
	want := []string{"/local/alpha.txt", "/local/gamma.txt"}
	if !s.HasClipboard() || s.ClipRemote || !reflect.DeepEqual(s.ClipPaths, want) {
		t.Fatalf("copy selection=%v remote=%v", s.ClipPaths, s.ClipRemote)
	}
	for _, menu := range [][]gui.MenuItemCfg{localItemMenu(ctrl, tab, s, s.LocalEntries[0]).Items, localBlankMenu(ctrl, tab, s).Items, remoteBlankMenu(ctrl, tab, s).Items} {
		if !menuIDs(menu)["paste"] {
			t.Error("local source missing Paste in a destination menu")
		}
	}
	menuAction(t, cfg.Items, "cut", w)
	if s.ClipRemote || !reflect.DeepEqual(s.ClipPaths, want) {
		t.Fatal("cut changed selected sources")
	}
	ctrl.SFTPCopyRemote(w, "session", []string{"/remote/alpha.txt"})
	if !s.ClipRemote || !menuIDs(localBlankMenu(ctrl, tab, s).Items)["paste"] {
		t.Fatal("remote clipboard cannot paste into local blank area")
	}
	menuAction(t, cfg.Items, "deselect", w)
	if len(s.LocalPaths()) != 0 {
		t.Fatal("Deselect action did not clear selection")
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		items := localPermissionItems(goos, ctrl, "session", func() []string { return want })
		if (len(items) == 2) != (goos == "linux") {
			t.Errorf("permission controls on %s: %v", goos, menuIDs(items))
		}
	}
	ids := menuIDs(cfg.Items)
	if ids["chmod"] != (runtime.GOOS == "linux") || ids["chown"] != (runtime.GOOS == "linux") {
		t.Fatal("actual local permissions do not follow runtime OS")
	}
}

func TestLocalMenuRightClickSelectionAndDirectoryActions(t *testing.T) {
	w, s := newSFTPInteractionWindow(t)
	s.LocalSelected["/local/alpha.txt"], s.LocalSelected["/local/gamma.txt"] = true, true
	tab := &app.Tab{SessID: "session"}
	cfg := localItemMenu(&app.Controller{}, tab, s, s.LocalEntries[2])
	cfg.OnAnyClick(gui.EventCtx{Window: w, Event: &gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseRight}})
	if len(s.LocalPaths()) != 2 {
		t.Fatal("selected row right-click lost multiselection")
	}
	cfg = localItemMenu(&app.Controller{}, tab, s, s.LocalEntries[1])
	cfg.OnAnyClick(gui.EventCtx{Window: w, Event: &gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseRight}})
	if !reflect.DeepEqual(s.LocalPaths(), []string{"/local/beta.txt"}) {
		t.Fatal("unselected row did not become target")
	}
	directory := localItemMenu(&app.Controller{}, tab, s, localfs.Entry{Name: "folder", Path: "/local/folder", IsDir: true})
	if menuIDs(directory.Items)["edit"] {
		t.Fatal("directory offered text edit")
	}
}

func TestLocalFullMenuChinesePreviewAndGeometry(t *testing.T) {
	previous := i18n.Language()
	i18n.SetLanguage(i18n.LangZhCN)
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	w, s := newSFTPInteractionWindow(t)
	(&app.Controller{}).SFTPCopyRemote(w, "session", []string{"/remote/alpha.txt", "/remote/beta.txt"})
	s.LocalSelected["/local/alpha.txt"], s.LocalSelected["/local/beta.txt"] = true, true
	row := testFileLayout(t, w, "sftp-l-0").Shape
	x, y := row.X+row.Width/2, row.Y+row.Height/2
	w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseRight, MouseX: x, MouseY: y})
	w.EventFn(&gui.Event{Type: gui.EventMouseUp, MouseButton: gui.MouseRight, MouseX: x, MouseY: y})
	preview := os.Getenv("VELA_SFTP_MENU_PREVIEW")
	if preview == "" {
		preview = filepath.Join(t.TempDir(), "local-menu.png")
	}
	if err := soft.RenderToPNG(w, 2, preview); err != nil {
		t.Fatal(err)
	}
	menu := testFileLayout(t, w, w.FocusID()).Shape
	if menu.Width <= 0 || menu.Height <= 0 || menu.Y < 0 || menu.Y+menu.Height > 620 {
		t.Fatalf("menu outside window: x=%.1f y=%.1f w=%.1f h=%.1f", menu.X, menu.Y, menu.Width, menu.Height)
	}
	t.Logf("menu x=%.1f y=%.1f w=%.1f h=%.1f", menu.X, menu.Y, menu.Width, menu.Height)
	local, remote := testFileLayout(t, w, paneID(false)).Shape, testFileLayout(t, w, paneID(true)).Shape
	if delta := local.Width - remote.Width; delta > 1 || delta < -1 {
		t.Fatalf("pane delta=%.1f", delta)
	}
	if row.Height < rowHeight || local.X >= remote.X {
		t.Fatal("local menu changed pane layout")
	}
	t.Logf("local x=%.1f y=%.1f w=%.1f h=%.1f remote x=%.1f y=%.1f w=%.1f h=%.1f row=%.1f preview=%s", local.X, local.Y, local.Width, local.Height, remote.X, remote.Y, remote.Width, remote.Height, row.Height, preview)
}
