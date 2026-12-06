package app

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/system"
)

func (c *Controller) SFTPEditLocal(w *gui.Window, sessID, localPath string) {
	go func() {
		if err := system.OpenPath(localPath); err != nil {
			w.QueueCommand(func(*gui.Window) { c.sftpPaneError(sessID, err) })
		}
	}()
}

func (c *Controller) SFTPDeleteLocal(w *gui.Window, sessID string, paths []string) {
	if len(paths) == 0 {
		return
	}
	paths = append([]string(nil), paths...)
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogConfirm, Title: i18n.T("sftp.confirm_delete_title"), Body: deletePrompt(paths), DefaultButton: gui.DialogButtonNo,
		OnOkYes: func(ww *gui.Window) {
			c.runSFTPPaneOp(ww, sessID, i18n.T("common.delete"), func(ctx context.Context) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return localfs.Delete(paths)
			}, nil)
		}})
}

func (c *Controller) SFTPRenameLocal(w *gui.Window, sessID, source string) {
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T("common.rename"), Body: i18n.T("sftp.new_name"), Reply: filepath.Base(source),
		OnReply: func(reply string, ww *gui.Window) {
			c.runSFTPPaneOp(ww, sessID, i18n.T("common.rename"), func(context.Context) error { return localfs.Rename(source, strings.TrimSpace(reply)) }, nil)
		}})
}

func (c *Controller) SFTPCreateLocal(w *gui.Window, sessID string, directory bool) {
	s := gui.State[State](w).SFTP[sessID]
	if s == nil || s.LocalDir == "" {
		return
	}
	dir := s.LocalDir
	title, label := "sftp.new_file", "sftp.filename"
	if directory {
		title, label = "sftp.new_folder", "sftp.folder_name"
	}
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T(title), Body: i18n.T(label),
		OnReply: func(reply string, ww *gui.Window) {
			c.runSFTPPaneOp(ww, sessID, i18n.T(title), func(context.Context) error { return localfs.Create(dir, strings.TrimSpace(reply), directory) }, nil)
		}})
}

func (c *Controller) SFTPCompressLocal(w *gui.Window, sessID string, paths []string) {
	s := gui.State[State](w).SFTP[sessID]
	if s == nil || len(paths) == 0 {
		return
	}
	dir, paths := s.LocalDir, append([]string(nil), paths...)
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T("sftp.compress"), Body: i18n.T("sftp.filename") + " (.zip)", Reply: filepath.Base(paths[0]) + ".zip",
		OnReply: func(reply string, ww *gui.Window) {
			name := strings.TrimSpace(reply)
			if !localfs.ValidName(name) {
				c.toast(gui.ToastError, "", i18n.T("sftp.local_operation_failed"))
				return
			}
			if !strings.HasSuffix(strings.ToLower(name), ".zip") {
				name += ".zip"
			}
			c.runSFTPPaneOp(ww, sessID, i18n.T("sftp.busy_compress"), func(ctx context.Context) error { return localfs.CompressZip(ctx, paths, filepath.Join(dir, name)) }, nil)
		}})
}

func (c *Controller) SFTPDecompressLocal(w *gui.Window, sessID string, paths []string) {
	var archives []string
	for _, source := range paths {
		name := strings.ToLower(source)
		for _, suffix := range []string{".zip", ".tar", ".tar.gz", ".tgz"} {
			if strings.HasSuffix(name, suffix) {
				archives = append(archives, source)
				break
			}
		}
	}
	if len(archives) == 0 {
		c.toast(gui.ToastError, "", i18n.T("sftp.no_archive_items"))
		return
	}
	c.runSFTPPaneOp(w, sessID, i18n.T("sftp.busy_extract"), func(ctx context.Context) error {
		for _, source := range archives {
			if err := localfs.ExtractArchive(ctx, source); err != nil {
				return err
			}
		}
		return nil
	}, nil)
}

// Linux alone exposes local Unix mode/owner changes. These handlers retain the
// same guard even if called outside the context menu.
func (c *Controller) SFTPChmodLocal(w *gui.Window, sessID string, paths []string) {
	if runtime.GOOS != "linux" || len(paths) == 0 {
		return
	}
	paths = append([]string(nil), paths...)
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T("sftp.chmod_title"), Body: i18n.T("sftp.chmod_example"),
		OnReply: func(reply string, ww *gui.Window) {
			bits, ok := parseModeInput(reply)
			if !ok {
				c.toast(gui.ToastError, "", i18n.T("sftp.invalid_chmod"))
				return
			}
			c.runSFTPPaneOp(ww, sessID, i18n.T("sftp.chmod_title"), func(context.Context) error { return localfs.Chmod(paths, bits) }, nil)
		}})
}

func (c *Controller) SFTPChownLocal(w *gui.Window, sessID string, paths []string) {
	if runtime.GOOS != "linux" || len(paths) == 0 {
		return
	}
	paths = append([]string(nil), paths...)
	w.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T("sftp.chown_title"), Body: "UID",
		OnReply: func(reply string, ww *gui.Window) {
			uid, ok := parseID(reply)
			if !ok || uid < 0 {
				c.toast(gui.ToastError, "", i18n.T("sftp.invalid_uid_gid"))
				return
			}
			ww.Dialog(gui.DialogCfg{DialogType: gui.DialogPrompt, Title: i18n.T("sftp.chown_title"), Body: "GID",
				OnReply: func(reply string, www *gui.Window) {
					gid, ok := parseID(reply)
					if !ok || gid < 0 {
						c.toast(gui.ToastError, "", i18n.T("sftp.invalid_uid_gid"))
						return
					}
					c.runSFTPPaneOp(www, sessID, i18n.T("sftp.chown_title"), func(context.Context) error { return localfs.Chown(paths, uid, gid) }, nil)
				}})
		}})
}
