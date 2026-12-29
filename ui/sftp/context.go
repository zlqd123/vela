package sftpui

import (
	"path"
	"strings"
	"time"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
)

// copyPaths puts paths on the clipboard one per line and confirms it.
func copyPaths(ctx gui.EventCtx, paths []string) {
	ctx.Window.SetClipboard(strings.Join(paths, "\n"))
	ctx.Window.Toast(gui.ToastCfg{
		Body:     i18n.T("common.copied"),
		Severity: gui.ToastSuccess,
		Duration: 2 * time.Second,
	})
}

// --- remote menu items shared by the row and blank-area menus ---

// fileMenuText shows a pane shortcut using the menu's public text API. The
// toolkit only provides a separate hint column for globally registered commands;
// these focus-scoped actions must remain local to the SFTP file list.
func fileMenuText(key string, shortcut gui.KeyCode) string {
	return i18n.T(key) + " (" + (gui.Shortcut{Key: shortcut, Modifiers: gui.ModCtrl}).String() + ")"
}

// remotePasteItem is the Paste entry for internal or system file clipboard data.
func remotePasteItem(ctrl *app.Controller, sessID string) gui.MenuItemCfg {
	return gui.MenuItemCfg{ID: "paste", Text: fileMenuText("sftp.paste", gui.KeyV), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
		ctrl.SFTPPasteRemote(ctx.Window, sessID)
	}}
}

func remoteDeselectItem(s *app.SFTPState) gui.MenuItemCfg {
	return gui.MenuItemCfg{ID: "deselect", Text: i18n.T("sftp.deselect"), Action: func(_ *gui.MenuItemCfg, _ gui.EventCtx) {
		s.ClearRemoteSelection()
	}}
}

func remoteRefreshItem(ctrl *app.Controller, sessID string) gui.MenuItemCfg {
	return gui.MenuItemCfg{ID: "refresh", Text: i18n.T("common.refresh"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
		ctrl.SFTPRefreshRemote(ctx.Window, sessID)
	}}
}

// remoteNewItems returns the New File / New Folder entries.
func remoteNewItems(ctrl *app.Controller, sessID string) []gui.MenuItemCfg {
	return []gui.MenuItemCfg{
		{ID: "newfile", Text: i18n.T("sftp.new_file"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPCreateRemote(ctx.Window, sessID, false)
		}},
		{ID: "newfolder", Text: i18n.T("sftp.new_folder"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPCreateRemote(ctx.Window, sessID, true)
		}},
	}
}

// remoteUploadItems returns the Upload File / Upload Folder entries.
func remoteUploadItems(ctrl *app.Controller, sessID string) []gui.MenuItemCfg {
	return []gui.MenuItemCfg{
		{ID: "uploadfile", Text: i18n.T("sftp.upload_file"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPUploadFileDialog(ctx.Window, sessID)
		}},
		{ID: "uploadfolder", Text: i18n.T("sftp.upload_folder"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPUploadFolderDialog(ctx.Window, sessID)
		}},
	}
}

// remoteItemMenu builds the right-click menu for one remote row.
func remoteItemMenu(ctrl *app.Controller, tab *app.Tab, s *app.SFTPState, e sftp.FileInfo) gui.ContextMenuCfg {
	sessID := tab.SessID
	path := remotePathOf(s, e.Name)
	// targetPaths returns the selected paths, falling back to the row
	// the menu was opened on.
	targetPaths := func() []string {
		paths := s.RemotePaths()
		if len(paths) == 0 {
			paths = []string{path}
		}
		return paths
	}
	var items []gui.MenuItemCfg
	// Directories cannot be opened in the editor.
	if !e.IsDir {
		if app.SFTPCanViewFile(e) {
			items = append(items, gui.MenuItemCfg{ID: "view", Text: i18n.T("sftp.view"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
				ctrl.SFTPViewRemote(ctx.Window, sessID, path)
			}})
		}
		items = append(items, gui.MenuItemCfg{ID: "edit", Text: i18n.T("common.edit"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPEditRemote(ctx.Window, sessID, path)
		}})
	}
	items = append(items,
		gui.MenuItemCfg{ID: "copy", Text: fileMenuText("common.copy", gui.KeyC), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPCopyRemote(ctx.Window, sessID, targetPaths())
		}},
		gui.MenuItemCfg{ID: "cut", Text: fileMenuText("sftp.cut", gui.KeyX), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPCutRemote(ctx.Window, sessID, targetPaths())
		}},
	)
	// Windows may hold files copied from outside Vela.
	if ctrl.SFTPCanPaste(s) {
		items = append(items, remotePasteItem(ctrl, sessID))
	}
	// Archives require remote command execution; basic file operations
	// below continue to use the file protocol when no shell is available.
	if !termio.IsFileProtocol(tab.Protocol) && (ctrl == nil || ctrl.SFTPRemoteExecAllowed(sessID)) {
		items = append(items,
			gui.MenuSeparator(),
			gui.MenuItemCfg{ID: "compress", Text: i18n.T("sftp.compress"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
				ctrl.SFTPCompressRemote(ctx.Window, sessID, entryNames(targetPaths()))
			}},
			gui.MenuItemCfg{ID: "decompress", Text: i18n.T("sftp.decompress"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
				ctrl.SFTPDecompressRemote(ctx.Window, sessID, targetPaths())
			}},
		)
	}
	items = append(items,
		gui.MenuSeparator(),
		gui.MenuItemCfg{ID: "download", Text: i18n.T("sftp.download"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			// The row menu asks for a target folder; the transfer column
			// button keeps downloading into the local pane dir.
			ctrl.SFTPDownloadRemotePathsDialog(ctx.Window, sessID, targetPaths())
		}},
		gui.MenuItemCfg{ID: "copy_path", Text: i18n.T("sftp.copy_path"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			copyPaths(ctx, targetPaths())
		}},
		gui.MenuItemCfg{ID: "delete", Text: fileMenuText("common.delete", gui.KeyD), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPDeleteRemote(ctx.Window, sessID, targetPaths())
		}},
		gui.MenuItemCfg{ID: "rename", Text: i18n.T("common.rename"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPRenameRemote(ctx.Window, sessID, path)
		}},
	)
	caps := remoteCapabilities(ctrl, tab)
	if caps.Permissions {
		items = append(items, gui.MenuItemCfg{ID: "chmod", Text: i18n.T("sftp.chmod"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPChmodRemote(ctx.Window, sessID, path)
		}})
	}
	if caps.Ownership {
		items = append(items, gui.MenuItemCfg{ID: "chown", Text: i18n.T("sftp.chown"), Action: func(_ *gui.MenuItemCfg, ctx gui.EventCtx) {
			ctrl.SFTPChownRemote(ctx.Window, sessID, path)
		}})
	}
	items = append(items, gui.MenuSeparator(),
		remoteDeselectItem(s),
		remoteRefreshItem(ctrl, sessID),
		gui.MenuSeparator(),
	)
	items = append(items, remoteNewItems(ctrl, sessID)...)
	items = append(items, remoteUploadItems(ctrl, sessID)...)

	return gui.ContextMenuCfg{
		ID:     "sftp-remote-menu",
		Sizing: gui.FillFit, // width fills the pane, height hugs the row
		// The wrapper Column otherwise takes the theme's medium
		// padding, which inflates every row's spacing.
		Padding: gui.PaddingNone,
		Items:   items,
		Content: []gui.View{},
		OnAnyClick: func(ctx gui.EventCtx) {
			// Right-click on an unselected row selects only that row
			// so menu actions apply to it.
			ev := ctx.Event
			if ev != nil && ev.Type == gui.EventMouseDown && ev.MouseButton == gui.MouseRight {
				name := e.Name
				if !s.RemoteSelected[name] {
					s.ClearRemoteSelection()
					s.RemoteSelected[name] = true
				}
				s.ActiveRemote = true
				s.RemoteAnchor = name
			}
		},
	}
}

// remoteCapabilities follows the connected client's abilities; disconnected
// SFTP previews retain their existing permission controls.
func remoteCapabilities(ctrl *app.Controller, tab *app.Tab) remotefs.Capabilities {
	if ctrl != nil && ctrl.SFTPManager() != nil {
		return ctrl.SFTPManager().Capabilities(tab.SessID)
	}
	legacy := tab.Protocol == "" || tab.Protocol == termio.ProtocolSSH || tab.Protocol == termio.ProtocolSFTP
	return remotefs.Capabilities{Permissions: legacy, Ownership: legacy, Symlinks: legacy}
}

// entryNames reduces full remote paths to basenames for archive members.
func entryNames(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, path.Base(p))
	}
	return out
}

// remoteBlankMenu is the right-click menu on empty remote pane area.
func remoteBlankMenu(ctrl *app.Controller, tab *app.Tab, s *app.SFTPState) gui.ContextMenuCfg {
	sessID := tab.SessID
	items := []gui.MenuItemCfg{}
	if ctrl.SFTPCanPaste(s) {
		items = append(items, remotePasteItem(ctrl, sessID))
	}
	items = append(items,
		remoteDeselectItem(s),
		remoteRefreshItem(ctrl, sessID),
		gui.MenuSeparator(),
	)
	items = append(items, remoteNewItems(ctrl, sessID)...)
	items = append(items, gui.MenuSeparator())
	items = append(items, remoteUploadItems(ctrl, sessID)...)
	return gui.ContextMenuCfg{
		ID:      "sftp-remote-blank-menu",
		Sizing:  gui.FillFill,
		Padding: gui.PaddingNone,
		Items:   items,
	}
}
