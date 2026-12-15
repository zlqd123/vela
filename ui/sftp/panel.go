// Package sftpui renders the shared file panel, either as the
// entire session stage or as an SSH terminal overlay. Backend work
// goes through *app.Controller methods.
package sftpui

import (
	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/layout"
)

// View fills its allocated stage. SSH may place it above a terminal;
// file protocols use it directly and keep the file interface open.
func View(w *gui.Window, ctrl *app.Controller, tab *app.Tab) gui.View {
	sessID := tab.SessID
	s := ctrl.SFTPStateFor(w, sessID)
	th := gui.CurrentTheme()

	var body gui.View
	switch {
	case s == nil:
		body = gui.Label(i18n.T("common.loading"), th.TextStyleSecondary)
	case s.Status == app.SFTPLoading && len(s.RemoteEntries) == 0 && len(s.LocalEntries) == 0:
		body = gui.Label(i18n.T("common.loading"), th.TextStyleSecondary)
	case s.Status == app.SFTPError && len(s.RemoteEntries) == 0:
		body = gui.Column(gui.ContainerCfg{
			Sizing:  gui.FillFill,
			VAlign:  gui.VAlignMiddle,
			HAlign:  gui.HAlignCenter,
			Spacing: gui.SpacingMedium,
			Content: []gui.View{
				gui.Text(gui.TextCfg{Text: s.Err, TextStyle: th.TextStyleError}),
				gui.Button(gui.ButtonCfg{
					ID:      "sftp-retry",
					Label:   i18n.T("common.retry"),
					Variant: gui.ButtonSecondary,
					OnClick: func(ctx gui.EventCtx) {
						ctx.Consume()
						s.Status = app.SFTPLoading
						s.Err = ""
						ctrl.OpenSFTP(ctx.Window, tab.ID)
					},
				}),
			},
		})
	default:
		body = panesRow(w, ctrl, tab, s)
	}

	return gui.Column(layout.Flush(gui.ContainerCfg{
		// OpenSFTP parks keyboard focus here; Escape closes only an SSH
		// overlay. File protocols keep this as their permanent session stage.
		ID:           app.SFTPPanelID,
		Focusable:    true,
		Sizing:       gui.FillFill,
		Color:        th.ColorBackground,
		Padding:      gui.PaddingSmall,
		Clip:         true,
		ClipContents: true,
		OnAnyClick:   swallowUnhandled,
		OnMouseDown:  swallowUnhandled,
		OnMouseUp:    swallowUnhandled,
		OnMouseMove:  swallowUnhandled,
		OnChar:       swallowUnhandled,
		OnKeyDown:    func(ctx gui.EventCtx) { panelKey(ctx, ctrl, tab) },
		OnKeyUp:      swallowUnhandled,
		Content: []gui.View{
			body,
		},
	}))
}

// swallowUnhandled eats events no child claimed so nothing leaks
// toward the terminal layer or shell chrome.
func swallowUnhandled(ctx gui.EventCtx) {
	if !ctx.Handled() {
		ctx.Consume()
	}
}

// panelKey handles Escape and file shortcuts only while the file list owns
// focus. Inputs, menus and dialogs retain their own keyboard handling; global
// application commands are dispatched by go-gui before this callback.
func panelKey(ctx gui.EventCtx, ctrl *app.Controller, tab *app.Tab) {
	e := ctx.Event
	if e != nil && e.Type == gui.EventKeyDown && !ctx.Handled() && !ctx.Window.DialogIsVisible() {
		switch {
		case e.KeyCode == gui.KeyEscape:
			if s := ctrl.SFTPStateFor(ctx.Window, tab.SessID); s != nil && s.DragTargetPane != "" {
				ctx.Window.MouseCancel()
			} else if !termio.IsFileProtocol(tab.Protocol) {
				ctrl.CloseSFTP(ctx.Window, tab.ID)
			}
		case ctx.Window.IsFocus(ctx.EffID(app.SFTPPanelID)) &&
			((e.KeyCode == gui.KeyDelete && e.Modifiers == 0) ||
				(e.KeyCode != gui.KeyDelete && e.Modifiers == gui.ModCtrl)):
			fileShortcut(ctx, ctrl, tab)
		default:
			swallowUnhandled(ctx)
			return
		}
		ctx.Consume()
		return
	}
	swallowUnhandled(ctx)
}

// fileShortcut reuses the right-click actions, including their shared clipboard,
// overwrite confirmation, delete confirmation and transfer-before-delete behavior
// for cross-pane cuts.
func fileShortcut(ctx gui.EventCtx, ctrl *app.Controller, tab *app.Tab) {
	s := ctrl.SFTPStateFor(ctx.Window, tab.SessID)
	if s == nil || s.Status != app.SFTPReady || s.DragTargetPane != "" || ctx.Event.KeyRepeat {
		return
	}
	switch ctx.Event.KeyCode {
	case gui.KeyA:
		if s.ActiveRemote {
			s.SelectAllRemote()
		} else {
			s.SelectAllLocal()
		}
	case gui.KeyC:
		if s.ActiveRemote {
			ctrl.SFTPCopyRemote(ctx.Window, tab.SessID, s.RemotePaths())
		} else {
			ctrl.SFTPCopyLocal(ctx.Window, tab.SessID, s.LocalPaths())
		}
	case gui.KeyX:
		if s.ActiveRemote {
			ctrl.SFTPCutRemote(ctx.Window, tab.SessID, s.RemotePaths())
		} else {
			ctrl.SFTPCutLocal(ctx.Window, tab.SessID, s.LocalPaths())
		}
	case gui.KeyD, gui.KeyDelete:
		if s.ActiveRemote {
			ctrl.SFTPDeleteRemote(ctx.Window, tab.SessID, s.RemotePaths())
		} else {
			ctrl.SFTPDeleteLocal(ctx.Window, tab.SessID, s.LocalPaths())
		}
	case gui.KeyV:
		if s.ActiveRemote {
			ctrl.SFTPPasteRemote(ctx.Window, tab.SessID)
		} else {
			ctrl.SFTPPasteLocal(ctx.Window, tab.SessID)
		}
	}
}

// focusFilePane also works for empty directories. Do not consume the press:
// the enclosing blank-area context menu must still receive right-clicks.
func focusFilePane(ctx gui.EventCtx, s *app.SFTPState, remote bool) {
	e := ctx.Event
	if e != nil && e.Type == gui.EventMouseDown && !ctx.Handled() &&
		(e.MouseButton == gui.MouseLeft || e.MouseButton == gui.MouseRight) {
		s.ActiveRemote = remote
		ctx.Window.SetFocus(ctx.EffID(app.SFTPPanelID))
	}
}

// panesRow lays out local | transfer column | remote, with a thin
// separator on each side of the transfer column.
func panesRow(w *gui.Window, ctrl *app.Controller, tab *app.Tab, s *app.SFTPState) gui.View {
	th := gui.CurrentTheme()
	return gui.Row(layout.Flush(gui.ContainerCfg{
		ID:      "sftp-panes",
		Sizing:  gui.FillFill,
		Spacing: gui.NoSpacing,
		Content: []gui.View{
			paneView(w, ctrl, tab, s, false),
			vDivider(th),
			transferColumn(ctrl, tab, s),
			vDivider(th),
			paneView(w, ctrl, tab, s, true),
		},
	}))
}

// vDivider is the 1px separator between a file pane and the transfer
// column. ColorInterior reads clearly against the panel surface,
// unlike the faint default border color.
func vDivider(th gui.Theme) gui.View {
	return gui.Column(layout.Flush(gui.ContainerCfg{
		Sizing: gui.FixedFill,
		Width:  1,
		Color:  th.ColorInterior,
	}))
}
