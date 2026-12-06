package sftpui

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/layout"
)

func TestRemoteDragHitsLocalPaneInsideRealNestedView(t *testing.T) {
	w, s := newSFTPInteractionWindow(t)
	ctrl := &app.Controller{}
	w.SetView(func(win *gui.Window) gui.View {
		st := gui.State[app.State](win)
		return gui.Column(layout.Flush(gui.ContainerCfg{
			ID: "agent-split", Sizing: gui.FillFill,
			Content: []gui.View{
				gui.Row(layout.Flush(gui.ContainerCfg{Sizing: gui.FillFixed, Height: 66})),
				gui.Row(layout.Flush(gui.ContainerCfg{
					Sizing: gui.FillFill,
					Content: []gui.View{
						gui.Column(layout.Flush(gui.ContainerCfg{Sizing: gui.FixedFill, Width: 180})),
						gui.Column(layout.Flush(gui.ContainerCfg{
							ID: "pane:first", Sizing: gui.FillFill,
							Content: []gui.View{View(win, ctrl, &st.Tabs[0])},
						})),
					},
				})),
			},
		}))
	})
	for _, row := range []string{"sftp-r-0", "sftp-r-2"} {
		source := testFileLayout(t, w, row).Shape
		target := testFileLayout(t, w, paneID(false)).Shape
		x, y := source.X+source.Width/2, source.Y+source.Height/2
		tx, ty := target.X+target.Width/2, target.Y+target.Height/2
		w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y})
		w.TestRender(nil)
		w.EventFn(&gui.Event{Type: gui.EventMouseMove, MouseX: tx, MouseY: ty})
		if !s.DragOverTarget {
			t.Fatalf("nested local pane missed: source=(%.1f,%.1f) target=(%.1f,%.1f)", x, y, tx, ty)
		}
		w.MouseCancel()
	}
}
