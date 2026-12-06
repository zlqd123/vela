package sftpui

import (
	"runtime"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/ui/app"
)

func localPasteItem(ctrl *app.Controller, sessID string) gui.MenuItemCfg {
	return gui.MenuItemCfg{ID: "paste", Text: fileMenuText("sftp.paste", gui.KeyV), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPPasteLocal(ctx.Window, sessID) }}
}

func localPaneItems(ctrl *app.Controller, sessID string, s *app.SFTPState) []gui.MenuItemCfg {
	return []gui.MenuItemCfg{
		{ID: "deselect", Text: i18n.T("sftp.deselect"), Action: func(_ *gui.MenuItemCfg, _ gui.EventCtx) { s.ClearLocalSelection() }},
		{ID: "refresh", Text: i18n.T("common.refresh"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPRefreshLocal(ctx.Window, sessID) }},
		gui.MenuSeparator(),
		{ID: "newfile", Text: i18n.T("sftp.new_file"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPCreateLocal(ctx.Window, sessID, false) }},
		{ID: "newfolder", Text: i18n.T("sftp.new_folder"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPCreateLocal(ctx.Window, sessID, true) }},
	}
}

func localPermissionItems(goos string, ctrl *app.Controller, sessID string, targets func() []string) []gui.MenuItemCfg {
	if goos != "linux" {
		return nil
	}
	return []gui.MenuItemCfg{
		{ID: "chmod", Text: i18n.T("sftp.chmod"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPChmodLocal(ctx.Window, sessID, targets()) }},
		{ID: "chown", Text: i18n.T("sftp.chown"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPChownLocal(ctx.Window, sessID, targets()) }},
	}
}

// Local operations parallel the remote menu, without exposing Unix ownership
// controls on Windows/macOS. Right-click preserves an existing multiselection.
func localItemMenu(ctrl *app.Controller, tab *app.Tab, s *app.SFTPState, e localfs.Entry) gui.ContextMenuCfg {
	sessID := tab.SessID
	targets := func() []string {
		paths := s.LocalPaths()
		if len(paths) == 0 {
			return []string{e.Path}
		}
		return paths
	}
	var items []gui.MenuItemCfg
	if !e.IsDir {
		items = append(items, gui.MenuItemCfg{ID: "edit", Text: i18n.T("common.edit"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPEditLocal(ctx.Window, sessID, e.Path) }})
	}
	items = append(items,
		gui.MenuItemCfg{ID: "copy", Text: fileMenuText("common.copy", gui.KeyC), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPCopyLocal(ctx.Window, sessID, targets()) }},
		gui.MenuItemCfg{ID: "cut", Text: fileMenuText("sftp.cut", gui.KeyX), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPCutLocal(ctx.Window, sessID, targets()) }})
	if ctrl.SFTPCanPaste(s) {
		items = append(items, localPasteItem(ctrl, sessID))
	}
	items = append(items, gui.MenuSeparator(),
		gui.MenuItemCfg{ID: "compress", Text: i18n.T("sftp.compress"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPCompressLocal(ctx.Window, sessID, targets()) }},
		gui.MenuItemCfg{ID: "decompress", Text: i18n.T("sftp.decompress"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPDecompressLocal(ctx.Window, sessID, targets()) }},
		gui.MenuSeparator(),
		gui.MenuItemCfg{ID: "upload", Text: i18n.T("sftp.upload"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPUploadLocalPaths(ctx.Window, sessID, targets()) }},
		gui.MenuItemCfg{ID: "copy_path", Text: i18n.T("sftp.copy_path"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { copyPaths(ctx, targets()) }},
		gui.MenuItemCfg{ID: "delete", Text: fileMenuText("common.delete", gui.KeyD), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPDeleteLocal(ctx.Window, sessID, targets()) }},
		gui.MenuItemCfg{ID: "rename", Text: i18n.T("common.rename"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) { ctrl.SFTPRenameLocal(ctx.Window, sessID, e.Path) }})
	items = append(items, localPermissionItems(runtime.GOOS, ctrl, sessID, targets)...)
	items = append(items, gui.MenuSeparator())
	items = append(items, localPaneItems(ctrl, sessID, s)...)
	return gui.ContextMenuCfg{ID: "sftp-local-item-menu", Sizing: gui.FillFit, Padding: gui.PaddingNone, Items: items, Content: []gui.View{},
		OnAnyClick: func(ctx gui.EventCtx) {
			ev := ctx.Event
			if ev != nil && ev.Type == gui.EventMouseDown && ev.MouseButton == gui.MouseRight {
				if !s.LocalSelected[e.Path] {
					s.LocalSelected = map[string]bool{e.Path: true}
				}
				s.ActiveRemote = false
				s.LocalAnchor = e.Path
			}
		}}
}

func localBlankMenu(ctrl *app.Controller, tab *app.Tab, s *app.SFTPState) gui.ContextMenuCfg {
	var items []gui.MenuItemCfg
	if ctrl.SFTPCanPaste(s) {
		items = append(items, localPasteItem(ctrl, tab.SessID))
	}
	items = append(items, localPaneItems(ctrl, tab.SessID, s)...)
	return gui.ContextMenuCfg{ID: "sftp-local-blank-menu", Sizing: gui.FillFill, Padding: gui.PaddingNone, Items: items}
}
