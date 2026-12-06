package app

import (
	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/ui/errtext"
)

// SFTPCopyLocalPaths copies dropped local paths into the current local pane.
// The source files are never moved or removed.
func (c *Controller) SFTPCopyLocalPaths(w *gui.Window, sessID string, paths []string) {
	st := gui.State[State](w)
	s := st.SFTP[sessID]
	if s == nil || len(paths) == 0 {
		return
	}
	targetDir := s.LocalDir
	if targetDir == "" {
		targetDir = c.initialLocalDir()
	}
	copiedPaths := append([]string(nil), paths...)
	c.copyDroppedLocalPaths(w, sessID, targetDir, copiedPaths, false)
}

func (c *Controller) copyDroppedLocalPaths(w *gui.Window, sessID, targetDir string, paths []string, overwrite bool) {
	paths = append([]string(nil), paths...)
	go func() {
		conflicts, err := localfs.CopyPaths(targetDir, paths, overwrite)
		if err != nil && c.logger != nil {
			c.logger.Warn("copy dropped local paths into sftp pane failed", zap.Error(err))
		}
		w.QueueCommand(func(w *gui.Window) {
			st := gui.State[State](w)
			s := st.SFTP[sessID]
			if s == nil {
				return
			}
			if err != nil {
				c.toast(gui.ToastError, "", errtext.Text(err))
				return
			}
			if !overwrite && len(conflicts) > 0 {
				w.Dialog(gui.DialogCfg{
					DialogType:    gui.DialogConfirm,
					Title:         i18n.T("sftp.confirm_overwrite_title"),
					Body:          overwritePrompt(conflicts),
					DefaultButton: gui.DialogButtonNo,
					OnOkYes: func(w *gui.Window) {
						c.copyDroppedLocalPaths(w, sessID, targetDir, paths, true)
					},
				})
				return
			}
			refreshDir := s.LocalDir
			if refreshDir == "" {
				refreshDir = targetDir
			}
			c.refreshLocal(w, sessID, refreshDir)
		})
	}()
}
