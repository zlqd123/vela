package sftpui

import (
	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/ui/app"
)

// dragOut hands a drag to the system once the pointer leaves the window.
type dragOut struct {
	// start begins a system drag of the rows and reports whether it ran
	// to its end on the calling thread. Remote rows have to be downloaded
	// first: start only begins that and the drag follows on its own.
	start func(w *gui.Window, paths []string) bool
	// abort gives up on a start that is still preparing.
	abort func()
}

// filePress owns a left press on a file row until the button is released
// or the drag is cancelled. A press that moves past the threshold drags
// the row: dropping it on the opposite pane transfers it, carrying it out
// of the window hands it to a system drag. A press that stays put only
// clicks the row on release, so starting a drag never changes the
// selection or opens a directory.
func filePress(s *app.SFTPState, sessID, key string, remote bool, out dragOut,
	transfer func(*gui.Window, string, []string), click func(gui.EventCtx),
) func(gui.EventCtx) {
	return func(down gui.EventCtx) {
		if down.Event == nil || down.Event.MouseButton != gui.MouseLeft {
			return
		}
		down.Consume()
		s.ActiveRemote = remote
		down.Window.SetFocus(down.EffID(app.SFTPPanelID))
		row := down.Layout.Shape
		startX, startY := row.X+down.Event.MouseX, row.Y+down.Event.MouseY
		rowID := down.EffID(row.ID)
		targetPane := paneID(!remote)
		targetID := down.EffID("sftp-panes") + gui.IDSep + targetPane
		localDir, remoteDir := s.LocalDir, s.RemoteDir
		paths := dragPaths(s, remote, key)
		s.DragTargetPane = targetPane
		dragged := false
		// exited: the pointer already left the window once, so the same
		// drag is not handed out again. staged: that hand-out is still
		// preparing and has to be given up if the drag ends first.
		exited, staged := false, false

		// Locked events use window coordinates and carry the current layout
		// root, so hit-testing remains accurate across redraws and resizes.
		update := func(ctx gui.EventCtx) {
			x, y := ctx.Event.MouseX, ctx.Event.MouseY
			dx, dy := x-startX, y-startY
			const threshold = 5
			if !dragged && dx*dx+dy*dy >= threshold*threshold {
				dragged = true
				s.LastLocalClick, s.LastRemoteClick = "", ""
			}
			if !dragged {
				return
			}
			s.DragOverTarget = s.Status == app.SFTPReady && localDir != "" && remoteDir != "" &&
				s.LocalNav == "" && s.RemoteNav == "" && overFileWidget(ctx, targetID)
			if s.DragOverTarget {
				ctx.Window.SetMouseCursorAll()
			} else {
				ctx.Window.SetMouseCursorNotAllowed()
			}
		}
		clear := func(w *gui.Window) {
			s.DragTargetPane, s.DragOverTarget = "", false
			w.SetMouseCursorArrow()
		}
		current := func(ctx gui.EventCtx) bool {
			st := gui.State[app.State](ctx.Window)
			tab := st.Active()
			return tab != nil && tab.SFTPOpen && tab.SessID == sessID && st.SFTP[sessID] == s &&
				!ctx.Window.DialogIsVisible() && s.LocalDir == localDir && s.RemoteDir == remoteDir
		}
		down.Window.MouseLock(gui.MouseLockCfg{
			MouseMove: func(ctx gui.EventCtx) {
				ctx.Consume()
				if !current(ctx) {
					ctx.Window.MouseCancel()
					return
				}
				update(ctx)
				if !dragged || exited || s.DragOverTarget || !outsideWindow(ctx) {
					return
				}
				exited = true
				if out.start(ctx.Window, paths) {
					// The system drag ran to its end; the platform took
					// the pointer capture meanwhile, which cancels a lock.
					ctx.Window.MouseUnlock()
					clear(ctx.Window)
					return
				}
				staged = true
			},
			MouseUp: func(ctx gui.EventCtx) {
				ctx.Consume()
				ctx.Window.MouseUnlock()
				defer clear(ctx.Window)
				if staged {
					out.abort()
				}
				if !current(ctx) {
					return
				}
				update(ctx)
				if s.DragOverTarget {
					transfer(ctx.Window, sessID, paths)
				} else if !dragged && overFileWidget(ctx, rowID) {
					click(ctx)
				}
			},
			Cancel: func(w *gui.Window) {
				clear(w)
				out.abort()
			},
		})
	}
}

// outsideWindow reports whether the pointer is beyond the window. The
// lock keeps receiving moves out there while the button is held.
func outsideWindow(ctx gui.EventCtx) bool {
	width, height := ctx.Window.WindowSize()
	x, y := ctx.Event.MouseX, ctx.Event.MouseY
	return x < 0 || y < 0 || x >= float32(width) || y >= float32(height)
}

func overFileWidget(ctx gui.EventCtx, id string) bool {
	item, ok := ctx.Layout.FindByID(id)
	return ok && item.Shape.PointInShape(ctx.Event.MouseX, ctx.Event.MouseY)
}

// dragPaths snapshots the source at press time. A drag starting on an
// unselected row acts on that row even when other items are selected.
func dragPaths(s *app.SFTPState, remote bool, key string) []string {
	if remote {
		if s.RemoteSelected[key] {
			return s.RemotePaths()
		}
		return []string{remotePathOf(s, key)}
	}
	if s.LocalSelected[key] {
		return s.LocalPaths()
	}
	return []string{key}
}
