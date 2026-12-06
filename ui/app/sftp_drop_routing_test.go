package app

import (
	"reflect"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
)

func TestNativeSFTPDropBatchFollowsPaneHitTesting(t *testing.T) {
	c := &Controller{dropBatch: &nativeSFTPDropBatch{}}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 600, Height: 300, State: &State{}})
	pane := func(id string, remote bool) gui.View {
		return gui.Column(gui.ContainerCfg{
			ID: id, Sizing: gui.FillFill, Padding: gui.PaddingNone,
			OnFileDrop: func(ctx gui.EventCtx) {
				ctx.Consume()
				c.SFTPDropPaths(ctx.Window, "session", remote, []string{ctx.Event.FilePath})
			},
		})
	}
	w.SetView(func(*gui.Window) gui.View {
		return gui.Row(gui.ContainerCfg{
			ID: "panes", Sizing: gui.FillFill, Padding: gui.PaddingNone, Spacing: gui.NoSpacing,
			Content: []gui.View{pane("local", false), pane("remote", true)},
		})
	})
	root := w.TestRender(nil)
	for _, remote := range []bool{false, true} {
		leaf := "local"
		if remote {
			leaf = "remote"
		}
		ids := w.ResolveID(leaf)
		if len(ids) != 1 {
			t.Fatalf("ResolveID(%q) = %v", leaf, ids)
		}
		ly, ok := root.FindByID(ids[0])
		if !ok {
			t.Fatalf("pane %q missing", leaf)
		}
		for _, file := range []string{"first.txt", "second.txt"} {
			w.EventFn(&gui.Event{Type: gui.EventFileDropped, MouseX: ly.Shape.X + 10, MouseY: ly.Shape.Y + 10, FilePath: file})
		}
	}
	// A drop outside both panes must not enqueue an upload or local copy.
	w.EventFn(&gui.Event{Type: gui.EventFileDropped, MouseX: -10, MouseY: -10, FilePath: "outside.txt"})
	groups := c.dropBatch.groups
	if len(groups) != 2 {
		t.Fatalf("drop groups = %+v", groups)
	}
	for i, group := range groups {
		if group.sessionID != "session" || group.remote != (i == 1) || !reflect.DeepEqual(group.paths, []string{"first.txt", "second.txt"}) {
			t.Fatalf("group %d = %+v", i, group)
		}
	}
}
