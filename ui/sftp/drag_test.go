package sftpui

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/fonts"
	"github.com/ilaziness/vela/ui/layout"
)

func testFileLayout(t *testing.T, w *gui.Window, leaf string) *gui.Layout {
	t.Helper()
	root := w.TestRender(nil)
	for _, id := range w.ResolveID(leaf) {
		if item, ok := root.FindByID(id); ok && item.Shape != nil {
			return item
		}
	}
	t.Fatalf("no layout for %q", leaf)
	return nil
}

func newSFTPInteractionWindow(t *testing.T) (*gui.Window, *app.SFTPState) {
	t.Helper()
	s := &app.SFTPState{
		Status: app.SFTPReady, LocalDir: "/local", RemoteDir: "/remote",
		LocalInput: "/local", RemoteInput: "/remote",
		LocalSelected: map[string]bool{}, RemoteSelected: map[string]bool{},
	}
	for _, name := range []string{"alpha.txt", "beta.txt", "gamma.txt"} {
		s.LocalEntries = append(s.LocalEntries, localfs.Entry{Name: name, Path: "/local/" + name, Size: 2048})
		s.RemoteEntries = append(s.RemoteEntries, sftp.FileInfo{Name: name, Mode: "-rw-r--r--", Size: 4096})
	}
	st := &app.State{
		ActiveTab: "tab", Tabs: []app.Tab{{ID: "tab", Kind: app.TabSession, SessID: "session", SFTPOpen: true}},
		SFTP: map[string]*app.SFTPState{"session": s},
	}
	ctrl := &app.Controller{}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 1300, Height: 620, State: st})
	w.SetView(func(win *gui.Window) gui.View {
		return gui.Column(layout.Flush(gui.ContainerCfg{
			ID: app.SFTPPanelID, Sizing: gui.FillFill, Focusable: true,
			OnKeyDown: func(ctx gui.EventCtx) { panelKey(ctx, ctrl, &st.Tabs[0]) },
			Content:   []gui.View{panesRow(win, ctrl, &st.Tabs[0], s)},
		}))
	})
	w.TestRender(nil)
	return w, s
}

func clickSFTPRow(t *testing.T, w *gui.Window, leaf string, modifiers gui.Modifier) {
	t.Helper()
	shape := testFileLayout(t, w, leaf).Shape
	x, y := shape.X+shape.Width/2, shape.Y+shape.Height/2
	w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y, Modifiers: modifiers})
	w.EventFn(&gui.Event{Type: gui.EventMouseUp, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y, Modifiers: modifiers})
	w.TestRender(nil)
}

func TestSFTPRowMouseSelectionAndSelectAll(t *testing.T) {
	w, s := newSFTPInteractionWindow(t)
	clickSFTPRow(t, w, "sftp-r-0", 0)
	clickSFTPRow(t, w, "sftp-r-2", gui.ModCtrl)
	if want := []string{"/remote/alpha.txt", "/remote/gamma.txt"}; !reflect.DeepEqual(s.RemotePaths(), want) {
		t.Fatalf("Ctrl clicks = %v, want %v", s.RemotePaths(), want)
	}
	clickSFTPRow(t, w, "sftp-r-0", gui.ModShift)
	if len(s.RemotePaths()) != 3 {
		t.Fatalf("Shift click = %v", s.RemotePaths())
	}
	clickSFTPRow(t, w, "sftp-l-0", 0)
	w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: gui.KeyA, Modifiers: gui.ModCtrl})
	if len(s.LocalPaths()) != 3 || len(s.RemotePaths()) != 3 {
		t.Fatalf("Ctrl+A local=%v remote=%v", s.LocalPaths(), s.RemotePaths())
	}
}

func TestDragPathsKeepsSelectedRowsAndSourceOrder(t *testing.T) {
	_, s := newSFTPInteractionWindow(t)
	s.RemoteSelected["alpha.txt"], s.RemoteSelected["gamma.txt"] = true, true
	if want := []string{"/remote/alpha.txt", "/remote/gamma.txt"}; !reflect.DeepEqual(dragPaths(s, true, "gamma.txt"), want) {
		t.Fatalf("selected remote drag = %v", dragPaths(s, true, "gamma.txt"))
	}
	if want := []string{"/remote/beta.txt"}; !reflect.DeepEqual(dragPaths(s, true, "beta.txt"), want) {
		t.Fatalf("unselected remote drag = %v", dragPaths(s, true, "beta.txt"))
	}
	if len(s.RemoteSelected) != 2 {
		t.Fatal("starting a drag changed selection")
	}
}

func TestSFTPDragBetweenPanesAndCancel(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, cancel := range []bool{false, true} {
			w, s := newSFTPInteractionWindow(t)
			var got []string
			clicks := 0
			key := "/local/alpha.txt"
			if remote {
				key = "alpha.txt"
			}
			ctrl := &app.Controller{}
			w.SetView(func(win *gui.Window) gui.View {
				st := gui.State[app.State](win)
				return gui.Column(layout.Flush(gui.ContainerCfg{
					ID: app.SFTPPanelID, Focusable: true, Sizing: gui.FillFill,
					OnKeyDown: func(ctx gui.EventCtx) { panelKey(ctx, ctrl, &st.Tabs[0]) },
					Content: []gui.View{gui.Row(layout.Flush(gui.ContainerCfg{
						ID: "sftp-panes", Sizing: gui.FillFill,
						Content: []gui.View{
							gui.Column(layout.Flush(gui.ContainerCfg{
								ID: paneID(remote), Sizing: gui.FillFill,
								Content: []gui.View{gui.Row(layout.Flush(gui.ContainerCfg{
									ID: "drag-source", Sizing: gui.FillFixed, Height: 32,
									OnMouseDown: filePress(s, "session", key, remote,
										dragOut{start: func(*gui.Window, []string) bool { t.Fatal("internal drag reached system"); return false }, abort: func() {}},
										func(_ *gui.Window, _ string, paths []string) { got = paths },
										func(gui.EventCtx) { clicks++ }),
								}))},
							})),
							gui.Column(layout.Flush(gui.ContainerCfg{ID: paneID(!remote), Sizing: gui.FillFill})),
						},
					}))},
				}))
			})
			shape := testFileLayout(t, w, "drag-source").Shape
			x, y := shape.X+10, shape.Y+10
			target := testFileLayout(t, w, paneID(!remote)).Shape
			tx, ty := target.X+10, target.Y+10
			w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y})
			w.EventFn(&gui.Event{Type: gui.EventMouseMove, MouseX: tx, MouseY: ty})
			if !s.DragOverTarget {
				t.Fatalf("remote=%v: opposite pane was not hit", remote)
			}
			if cancel {
				w.EventFn(&gui.Event{Type: gui.EventKeyDown, KeyCode: gui.KeyEscape})
			}
			w.EventFn(&gui.Event{Type: gui.EventMouseUp, MouseButton: gui.MouseLeft, MouseX: tx, MouseY: ty})
			if cancel && got != nil || !cancel && len(got) != 1 || clicks != 0 {
				t.Fatalf("remote=%v cancel=%v: transfers=%v clicks=%d", remote, cancel, got, clicks)
			}
			if s.DragOverTarget || s.DragTargetPane != "" {
				t.Fatal("drag state was not cleared")
			}
		}
	}
}

func TestSFTPUpstreamLayoutPreview(t *testing.T) {
	previous := i18n.Language()
	i18n.SetLanguage(i18n.LangZhCN)
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	w, _ := newSFTPInteractionWindow(t)
	png := os.Getenv("VELA_SFTP_PREVIEW")
	if png == "" {
		png = filepath.Join(t.TempDir(), "sftp.png")
	}
	if err := soft.RenderToPNG(w, 2, png); err != nil {
		t.Fatal(err)
	}
	local := testFileLayout(t, w, paneID(false)).Shape
	remote := testFileLayout(t, w, paneID(true)).Shape
	row := testFileLayout(t, w, "sftp-l-0").Shape
	t.Logf("local x=%.1f w=%.1f remote x=%.1f w=%.1f row h=%.1f preview=%s", local.X, local.Width, remote.X, remote.Width, row.Height, png)
	if delta := local.Width - remote.Width; delta > 1 || delta < -1 {
		t.Fatalf("pane width difference = %.1f", delta)
	}
	if local.X >= remote.X || row.Height < rowHeight {
		t.Fatal("upstream split layout changed")
	}
}

func TestSFTPFontScalingKeepsTextInsideRows(t *testing.T) {
	previous := gui.CurrentTheme()
	t.Cleanup(func() { gui.SetTheme(previous) })
	for _, size := range []int{14, 18, 24} {
		cfg := config.Default()
		cfg.General.FontSize = size
		fonts.Apply(cfg)
		w, _ := newSFTPInteractionWindow(t)
		png := filepath.Join(t.TempDir(), "sftp.png")
		if preview := os.Getenv("VELA_SFTP_LARGE_PREVIEW"); preview != "" && size == 18 {
			png = preview
		}
		if err := soft.RenderToPNG(w, 2, png); err != nil {
			t.Fatal(err)
		}
		row := testFileLayout(t, w, "sftp-l-0").Shape
		name := testFileLayout(t, w, "sftp-l-0-name").Shape
		if name.Y < row.Y || name.Y+name.Height > row.Y+row.Height+0.5 {
			t.Fatalf("font=%d: name y=%.1f h=%.1f clipped by row y=%.1f h=%.1f", size, name.Y, name.Height, row.Y, row.Height)
		}
		if size == 14 && row.Height != rowHeight {
			t.Fatalf("default row height changed from %.1f to %.1f", rowHeight, row.Height)
		}
		t.Logf("font=%d rowHeight=%.1f nameHeight=%.1f", size, row.Height, name.Height)
	}
}
