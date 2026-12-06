package app

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/filedrag"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/internal/utils"
)

// sftpFileClipboardOffer links a Windows publication to its original pane. The
// pane can use the original remote paths; other programs receive verified local
// staging. Access to this record belongs to the UI thread.
type sftpFileClipboardOffer struct {
	session  string
	seq      uint64
	token    string
	ready    bool
	snapshot filedrag.ClipboardSnapshot
	cancel   context.CancelFunc
}

// InitSFTPFileClipboard is wired by the live main window, rather than by test
// controllers. Tests inject a private FileClipboard without touching user data.
func (c *Controller) InitSFTPFileClipboard() {
	if c.fileClipboard != nil {
		return
	}
	clipboard, err := filedrag.NewFileClipboard()
	if err != nil {
		if !errors.Is(err, filedrag.ErrClipboardUnsupported) {
			applog.L().Warn("initialize system file clipboard failed", zap.Error(err))
		}
		return
	}
	c.fileClipboard = clipboard
}

func (c *Controller) closeSFTPFileClipboard() {
	if c.fileOffer != nil && c.fileOffer.cancel != nil {
		c.fileOffer.cancel()
	}
	if c.fileClipboard != nil {
		if err := c.fileClipboard.Close(); err != nil {
			applog.L().Warn("close system file clipboard failed", zap.Error(err))
		}
	}
}

// SFTPCanPaste keeps Paste available for files copied in other applications.
// Clipboard I/O happens when the action is invoked, never in the View function.
func (c *Controller) SFTPCanPaste(s *SFTPState) bool {
	return s != nil && (s.HasClipboard() || (c != nil && c.fileClipboard != nil))
}

func (c *Controller) publishSFTPFileClipboard(w *gui.Window, sessID string, s *SFTPState) {
	if previous := c.fileOffer; previous != nil && previous.cancel != nil {
		previous.cancel()
	}
	clipboard := c.fileClipboard
	baseline, err := clipboard.Read()
	if err != nil {
		c.sftpPaneError(sessID, err)
		return
	}
	offer := &sftpFileClipboardOffer{session: sessID, seq: s.ClipSeq, token: utils.GenerateRandomID()}
	c.fileOffer = offer
	paths := append([]string(nil), s.ClipPaths...)
	move := s.ClipOp == clipCut
	if !s.ClipRemote {
		snapshot, err := clipboard.Publish(filedrag.ClipboardOffer{
			Paths: paths, Move: move, Token: offer.token,
			OnMove: func() { c.sftpExternalClipboardMove(w, offer, paths, nil, nil) },
		})
		if err != nil {
			c.sftpPaneError(sessID, err)
			return
		}
		offer.snapshot, offer.ready = snapshot, true
		c.sftpClipboardToast(move)
		return
	}
	mgr := c.SFTPManager()
	if mgr == nil {
		return
	}
	dir, err := filedrag.StageDir(c.userDataDir())
	if err != nil {
		c.sftpPaneError(sessID, err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	offer.cancel = cancel
	s.ClipBusy = true
	var export *sftp.ClipboardExport
	started := c.runSFTPPaneOp(w, sessID, i18n.T("sftp.busy_clipboard"), func(opCtx context.Context) error {
		stop := context.AfterFunc(opCtx, cancel)
		defer stop()
		var err error
		export, err = mgr.ExportClipboard(ctx, sessID, paths, dir)
		return err
	}, func(ww *gui.Window, success bool) {
		defer cancel()
		current := gui.State[State](ww).SFTP[sessID]
		if current != nil {
			current.ClipBusy = false
		}
		// Publish on the UI thread after rechecking the originating action.
		// Only the download runs in the worker; a stale completion cannot win
		// over a newer Copy even when that newer publication failed.
		if !success || ctx.Err() != nil || current == nil || current.ClipSeq != offer.seq || c.fileOffer != offer {
			filedrag.DiscardStaged(dir, 0)
			return
		}
		published, err := clipboard.Publish(filedrag.ClipboardOffer{
			Paths: export.Paths, Move: move, Token: offer.token, ExpectedSequence: &baseline.Sequence,
			OnMove:    func() { c.sftpExternalClipboardMove(ww, offer, paths, mgr, export) },
			OnRelease: func() { filedrag.DiscardStaged(dir, stagedDropRetention) },
		})
		if err != nil {
			filedrag.DiscardStaged(dir, 0)
			c.sftpPaneError(sessID, err)
			return
		}
		offer.snapshot, offer.ready = published, true
	})
	if !started {
		cancel()
		s.ClipBusy = false
		filedrag.DiscardStaged(dir, 0)
	}
}

func (c *Controller) sftpClipboardToast(move bool) {
	message := "common.copied"
	if move {
		message = "sftp.cut_done"
	}
	c.toast(gui.ToastSuccess, "", i18n.T(message))
}

// loadSFTPFileClipboard selects the current Windows clipboard, including text
// replacement, ahead of stale per-session data. Our originating session retains
// its direct remote-to-remote/cross-pane transfer path.
func (c *Controller) loadSFTPFileClipboard(w *gui.Window, sessID string) bool {
	s := gui.State[State](w).SFTP[sessID]
	if s == nil || s.ClipBusy {
		return false
	}
	if c.fileClipboard == nil {
		return s.HasClipboard()
	}
	snapshot, err := c.fileClipboard.Read()
	if err != nil {
		c.sftpPaneError(sessID, err)
		return false
	}
	if offer := c.fileOffer; offer != nil && offer.ready && offer.session == sessID &&
		offer.seq == s.ClipSeq && offer.token == snapshot.Token && len(snapshot.Paths) > 0 {
		return s.HasClipboard()
	}
	s.ClipSeq++
	s.ClipRemote, s.clipSystem = false, nil
	s.ClipPaths = append([]string(nil), snapshot.Paths...)
	s.ClipOp = clipNone
	if len(snapshot.Paths) == 0 {
		return false
	}
	s.ClipOp = clipCopy
	if snapshot.Move {
		s.ClipOp = clipCut
	}
	s.clipSystem = &snapshot
	return true
}

// Capture before asynchronous conflict checks. A successful old paste may
// acknowledge its source, but can never clear newer clipboard contents.
func (c *Controller) sftpClipboardCutCompletion(sessID string, s *SFTPState) func() {
	clipboard, imported, offer := c.fileClipboard, s.clipSystem, c.fileOffer
	if clipboard == nil {
		return func() {}
	}
	if imported != nil {
		snapshot := *imported
		return func() {
			if err := clipboard.Complete(snapshot, filedrag.EffectMove); err != nil && !errors.Is(err, filedrag.ErrClipboardChanged) {
				c.sftpPaneError(sessID, err)
			}
		}
	}
	if offer == nil || offer.session != sessID || offer.seq != s.ClipSeq {
		return func() {}
	}
	return func() {
		if offer.cancel != nil {
			offer.cancel()
		}
		if offer.ready {
			if err := clipboard.Clear(offer.snapshot); err != nil && !errors.Is(err, filedrag.ErrClipboardChanged) {
				c.sftpPaneError(sessID, err)
			}
		}
		if c.fileOffer == offer {
			c.fileOffer = nil
		}
	}
}

// The Shell only reports intent/completion. Remote originals are removed only
// after the backend proves every staged item was moved and all source hashes
// still match. No callback performs file I/O on the native STA or GUI thread.
func (c *Controller) sftpExternalClipboardMove(w *gui.Window, offer *sftpFileClipboardOffer, paths []string, mgr *sftp.Manager, export *sftp.ClipboardExport) {
	go func() {
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			return
		}
		var err error
		if export != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			err = mgr.FinishClipboardExportMove(ctx, offer.session, export)
			cancel()
		} else {
			for _, source := range paths {
				if _, statErr := os.Lstat(source); !errors.Is(statErr, os.ErrNotExist) {
					return // A partial/ambiguous move retains the clipboard selection.
				}
			}
		}
		w.QueueCommand(func(ww *gui.Window) {
			c.mu.Lock()
			closing := c.closing
			c.mu.Unlock()
			if closing {
				return
			}
			if err != nil {
				c.sftpPaneError(offer.session, err)
			} else {
				if clipboard := c.fileClipboard; clipboard != nil {
					current, readErr := clipboard.Read()
					if readErr == nil && current.Token == offer.token {
						if clearErr := clipboard.Clear(current); clearErr != nil && !errors.Is(clearErr, filedrag.ErrClipboardChanged) {
							c.sftpPaneError(offer.session, clearErr)
						}
					}
				}
				if s := gui.State[State](ww).SFTP[offer.session]; s != nil && s.ClipSeq == offer.seq {
					s.ClipOp, s.ClipPaths, s.clipSystem = clipNone, nil, nil
					s.ClipSeq++
				}
			}
			c.SFTPRefreshLocal(ww, offer.session)
			c.SFTPRefreshRemote(ww, offer.session)
		})
	}()
}
