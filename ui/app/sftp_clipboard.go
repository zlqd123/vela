package app

import (
	"context"
	"errors"
	"strings"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/ui/errtext"
	"github.com/ilaziness/vela/ui/layout"
)

func (c *Controller) setSFTPClipboard(w *gui.Window, sessID string, paths []string, remote bool, op sftpClipOp) {
	s := gui.State[State](w).SFTP[sessID]
	if s == nil || len(paths) == 0 {
		return
	}
	s.ClipOp, s.ClipRemote = op, remote
	s.ClipPaths = append([]string(nil), paths...)
	s.ClipSeq++
	s.clipSystem = nil
	if c.fileClipboard != nil {
		c.publishSFTPFileClipboard(w, sessID, s)
		return
	}
	c.sftpClipboardToast(op == clipCut)
}

func (c *Controller) SFTPCopyLocal(w *gui.Window, sessID string, paths []string) {
	c.setSFTPClipboard(w, sessID, paths, false, clipCopy)
}
func (c *Controller) SFTPCutLocal(w *gui.Window, sessID string, paths []string) {
	c.setSFTPClipboard(w, sessID, paths, false, clipCut)
}

// SFTPPasteLocal also accepts remote clipboard entries (download).
func (c *Controller) SFTPPasteLocal(w *gui.Window, sessID string) {
	if c.loadSFTPFileClipboard(w, sessID) {
		c.pasteSFTPClipboard(w, sessID, false)
	}
}

// pasteSFTPClipboard owns a snapshot of the session clipboard through conflict
// confirmation and completion. A later Copy cannot be cleared by an older Cut.
func (c *Controller) pasteSFTPClipboard(w *gui.Window, sessID string, toRemote bool) {
	s := gui.State[State](w).SFTP[sessID]
	if s == nil || !s.HasClipboard() || s.ClipBusy || transfersBusy(s) {
		return
	}
	paths := append([]string(nil), s.ClipPaths...)
	fromRemote, op, seq := s.ClipRemote, s.ClipOp, s.ClipSeq
	completeCut := c.sftpClipboardCutCompletion(sessID, s)
	destination := s.LocalDir
	if toRemote {
		destination = s.RemoteDir
	}
	mgr := c.SFTPManager()
	if destination == "" || ((fromRemote || toRemote) && mgr == nil) {
		return
	}
	s.ClipBusy = true
	release := func(ww *gui.Window) {
		if current := gui.State[State](ww).SFTP[sessID]; current != nil {
			current.ClipBusy = false
		}
	}
	request := sftp.ClipboardTransfer{Paths: paths, Destination: destination, FromRemote: fromRemote, Move: op == clipCut}
	go func() {
		var conflicts []string
		var err error
		if fromRemote != toRemote {
			conflicts, err = mgr.ClipboardConflicts(sessID, request)
		} else {
			conflicts, err = localfs.PasteConflicts(destination, paths)
		}
		w.QueueCommand(func(w *gui.Window) {
			if gui.State[State](w).SFTP[sessID] == nil {
				return
			}
			if err != nil {
				release(w)
				c.sftpPaneError(sessID, err)
				return
			}
			run := func(ww *gui.Window, overwrite bool) {
				request.Overwrite = overwrite
				label := i18n.T("sftp.busy_copy")
				if op == clipCut {
					label = i18n.T("sftp.busy_move")
				}
				started := c.runSFTPPaneOp(ww, sessID, label, func(ctx context.Context) error {
					if fromRemote != toRemote {
						return mgr.TransferClipboard(ctx, sessID, request)
					}
					var remaining []string
					var err error
					if op == clipCut {
						remaining, err = localfs.MovePathsContext(ctx, destination, paths, overwrite)
					} else {
						remaining, err = localfs.CopyPaths(destination, paths, overwrite)
					}
					if err == nil && len(remaining) != 0 {
						return errors.New(i18n.T("sftp.confirm_overwrite_title"))
					}
					return err
				}, func(ww *gui.Window, success bool) {
					release(ww)
					current := gui.State[State](ww).SFTP[sessID]
					if success && op == clipCut {
						completeCut()
					}
					if success && op == clipCut && current != nil && current.ClipSeq == seq {
						current.ClipOp = clipNone
						current.ClipPaths = nil
						current.ClipSeq++
					}
				})
				if !started {
					release(ww)
				}
			}
			if len(conflicts) == 0 {
				run(w, false)
				return
			}
			w.Dialog(gui.DialogCfg{DialogType: gui.DialogConfirm, Title: i18n.T("sftp.confirm_overwrite_title"), Body: i18n.Tf("sftp.confirm_replace_many", len(conflicts), strings.Join(conflicts, ", ")), DefaultButton: gui.DialogButtonNo,
				OnOkYes: func(ww *gui.Window) { run(ww, true) }, OnCancelNo: release})
		})
	}()
}

func (c *Controller) sftpPaneError(sessID string, err error) {
	applog.L().Warn("SFTP file operation failed", zap.String("session", sessID), zap.Error(err))
	c.toast(gui.ToastError, "", errtext.Text(err))
}

// runSFTPPaneOp runs filesystem work off the UI thread. The existing remote-op
// gate also keeps its modal dialog from colliding with an archive/remote paste.
func (c *Controller) runSFTPPaneOp(w *gui.Window, sessID, label string, fn func(context.Context) error, done func(*gui.Window, bool)) bool {
	c.mu.Lock()
	if c.remoteOpRunning {
		c.mu.Unlock()
		c.toast(gui.ToastInfo, "", i18n.T("sftp.please_wait"))
		return false
	}
	c.remoteOpRunning = true
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	layout.BusyDialog(w, label, cancel)
	go func() {
		defer cancel()
		err := fn(ctx)
		if err == nil {
			err = ctx.Err()
		}
		w.QueueCommand(func(w *gui.Window) {
			c.mu.Lock()
			c.remoteOpRunning = false
			c.mu.Unlock()
			w.DialogDismiss()
			if done != nil {
				done(w, err == nil)
			}
			switch {
			case err == nil:
				c.toast(gui.ToastSuccess, "", i18n.T("sftp.op_done"))
			case errors.Is(err, context.Canceled):
				c.toast(gui.ToastInfo, "", i18n.T("sftp.op_cancelled"))
			default:
				c.sftpPaneError(sessID, err)
			}
			c.SFTPRefreshLocal(w, sessID)
			if c.SFTPManager() != nil {
				c.SFTPRefreshRemote(w, sessID)
			}
		})
	}()
	return true
}
