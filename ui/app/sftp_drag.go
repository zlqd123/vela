package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/filedrag"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/internal/transfer"
	"github.com/ilaziness/vela/ui/errtext"
)

const (
	stagedDropRetention = 10 * time.Minute
	dragCancelWait      = 30 * time.Second
)

// SFTPDrag is the staged remote-file drag owned by one SFTP pane.
// Its transfer IDs are followed through the regular transfer progress path.
type SFTPDrag struct {
	SessionID string
	Dir       string

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	trackers  []*transfer.Tracker
	handedOff bool
}

func newSFTPDrag(sessionID, dir string) *SFTPDrag {
	ctx, cancel := context.WithCancel(context.Background())
	return &SFTPDrag{SessionID: sessionID, Dir: dir, ctx: ctx, cancel: cancel}
}

func (d *SFTPDrag) addTrackers(trackers []*transfer.Tracker) {
	d.mu.Lock()
	d.trackers = append(d.trackers, trackers...)
	d.mu.Unlock()
}

func (d *SFTPDrag) Trackers() []*transfer.Tracker {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*transfer.Tracker(nil), d.trackers...)
}

// SFTPDragOut starts a copy-only drag of local files, or begins preparing
// remote files in a private staging directory before handing them to OLE.
// Remote preparation is asynchronous because SFTP I/O must not stall the UI.
func (c *Controller) SFTPDragOut(w *gui.Window, sessID string, remote bool, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	if !remote {
		_, err := filedrag.DragOut(append([]string(nil), paths...))
		if err != nil {
			c.logSFTPDragError("local file drag failed", err)
		}
		// DragOut ran on the window's event thread. Even if OLE rejected it,
		// the press must not remain captured after crossing the window edge.
		return true
	}
	if w == nil || !filedrag.Supported() {
		return false
	}
	st := gui.State[State](w)
	s := st.SFTP[sessID]
	mgr := c.SFTPManager()
	if s == nil || s.Status != SFTPReady || mgr == nil {
		return false
	}
	dir, err := filedrag.StageDir(c.userDataDir())
	if err != nil {
		c.logSFTPDragError("create remote drag staging directory failed", err)
		c.toast(gui.ToastError, "", errtext.Text(err))
		return false
	}
	drag := newSFTPDrag(sessID, dir)
	if !c.claimSFTPDrag(drag) {
		drag.cancel()
		filedrag.DiscardStaged(dir, 0)
		return false
	}
	s.Drag = drag
	remotePaths := append([]string(nil), paths...)
	go c.prepareSFTPDrag(w, drag, mgr, remotePaths)
	return false
}

// SFTPDragOutAbort cancels a remote drag that was released before staging
// finished. Its worker waits for the transfers to stop before removing files.
func (c *Controller) SFTPDragOutAbort() {
	c.dragMu.Lock()
	drag := c.activeSFTPDrag
	if drag != nil {
		drag.mu.Lock()
		handedOff := drag.handedOff
		drag.mu.Unlock()
		if handedOff {
			drag = nil
		} else {
			c.activeSFTPDrag = nil
		}
	}
	c.dragMu.Unlock()
	if drag != nil {
		drag.cancel()
	}
}

func (c *Controller) claimSFTPDrag(drag *SFTPDrag) bool {
	c.dragMu.Lock()
	defer c.dragMu.Unlock()
	if c.activeSFTPDrag != nil {
		return false
	}
	c.activeSFTPDrag = drag
	return true
}

func (c *Controller) ownsSFTPDrag(drag *SFTPDrag) bool {
	c.dragMu.Lock()
	defer c.dragMu.Unlock()
	return c.activeSFTPDrag == drag
}

// markSFTPDragHandedOff suppresses MouseLock.Cancel from aborting the
// staging directory while OLE is consuming its paths.
func (c *Controller) markSFTPDragHandedOff(drag *SFTPDrag) bool {
	c.dragMu.Lock()
	defer c.dragMu.Unlock()
	if c.activeSFTPDrag != drag || drag.ctx.Err() != nil {
		return false
	}
	drag.mu.Lock()
	drag.handedOff = true
	drag.mu.Unlock()
	return true
}

func (c *Controller) releaseSFTPDrag(drag *SFTPDrag) {
	c.dragMu.Lock()
	if c.activeSFTPDrag == drag {
		c.activeSFTPDrag = nil
	}
	c.dragMu.Unlock()
	drag.cancel()
}

func (c *Controller) cancelSFTPDragForSession(sessID string) {
	c.dragMu.Lock()
	drag := c.activeSFTPDrag
	if drag != nil && (sessID == "" || drag.SessionID == sessID) {
		c.activeSFTPDrag = nil
	} else {
		drag = nil
	}
	c.dragMu.Unlock()
	if drag != nil {
		drag.cancel()
	}
}

func (c *Controller) prepareSFTPDrag(w *gui.Window, drag *SFTPDrag, mgr *sftp.Manager, remotePaths []string) {
	files, err := stageRemoteDragFiles(drag, mgr, remotePaths)
	safeToRemove := true
	if err != nil && len(drag.Trackers()) > 0 {
		drag.cancel()
		_, safeToRemove = c.waitSFTPDragTransfers(drag, mgr)
	} else if err == nil {
		err, safeToRemove = c.waitSFTPDragTransfers(drag, mgr)
	}
	if err != nil {
		c.releaseSFTPDrag(drag)
		if safeToRemove {
			filedrag.DiscardStaged(drag.Dir, 0)
		}
		if !errors.Is(err, context.Canceled) {
			c.logSFTPDragError("download remote files for drag failed", err)
		}
		c.queueSFTPDragState(w, drag, err)
		return
	}
	w.QueueCommand(func(w *gui.Window) {
		st := gui.State[State](w)
		tab := st.TabBySessID(drag.SessionID)
		s := st.SFTP[drag.SessionID]
		if !c.ownsSFTPDrag(drag) || drag.ctx.Err() != nil || s == nil || s.Drag != drag ||
			tab == nil || !tab.SFTPOpen || st.Active() != tab || !filedrag.ButtonHeld() || !c.markSFTPDragHandedOff(drag) {
			c.releaseSFTPDrag(drag)
			filedrag.DiscardStaged(drag.Dir, 0)
			c.clearSFTPDragState(w, drag)
			return
		}

		effect, dragErr := filedrag.DragOut(files)
		if dragErr != nil {
			c.logSFTPDragError("remote file drag failed", dragErr)
		}
		c.releaseSFTPDrag(drag)
		if dragErr == nil && effect != filedrag.EffectNone {
			filedrag.DiscardStaged(drag.Dir, stagedDropRetention)
		} else {
			filedrag.DiscardStaged(drag.Dir, 0)
		}
		c.clearSFTPDragState(w, drag)
	})
}

func stageRemoteDragFiles(drag *SFTPDrag, mgr *sftp.Manager, remotePaths []string) ([]string, error) {
	files := make([]string, 0, len(remotePaths))
	for i, remotePath := range remotePaths {
		if err := drag.ctx.Err(); err != nil {
			return nil, err
		}
		base := path.Base(remotePath)
		if !validWindowsDragName(base) {
			return nil, fmt.Errorf("unsupported remote filename for Windows drag: %q", base)
		}
		localDir := filepath.Join(drag.Dir, fmt.Sprintf("item-%03d", i))
		if err := os.Mkdir(localDir, 0700); err != nil {
			return nil, err
		}
		trackers, err := mgr.StageDownloads(drag.SessionID, localDir, []string{remotePath})
		if err != nil {
			return nil, err
		}
		drag.addTrackers(trackers)
		if len(trackers) != 1 {
			return nil, fmt.Errorf("remote drag download did not start for %q", remotePath)
		}
		files = append(files, filepath.Join(localDir, base))
	}
	return files, nil
}

func validWindowsDragName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if r < 32 || strings.ContainsRune(`\\/:*?"<>|`, r) {
			return false
		}
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
		return false
	}
	return true
}

func (c *Controller) waitSFTPDragTransfers(drag *SFTPDrag, mgr *sftp.Manager) (error, bool) {
	trackers := drag.Trackers()
	if len(trackers) == 0 {
		return errors.New("no remote drag transfers were started"), true
	}
	type result struct {
		id  string
		err error
	}
	results := make(chan result, len(trackers))
	pending := make(map[string]struct{}, len(trackers))
	for _, tracker := range trackers {
		pending[tracker.ID()] = struct{}{}
		go func(t *transfer.Tracker) {
			results <- result{id: t.ID(), err: t.Wait()}
		}(tracker)
	}

	cancelAll := func() {
		for _, tracker := range trackers {
			if err := mgr.CancelTransfer(tracker.ID()); err != nil && c.logger != nil {
				c.logger.Debug("cancel staged drag transfer failed", zap.String("id", tracker.ID()), zap.Error(err))
			}
		}
	}
	var cancelTimer *time.Timer
	var cancelC <-chan time.Time
	beginCancel := func() {
		if cancelTimer != nil {
			return
		}
		cancelAll()
		cancelTimer = time.NewTimer(dragCancelWait)
		cancelC = cancelTimer.C
	}
	ctxDone := drag.ctx.Done()
	cancelledByUser := false
	var transferErr error
	for len(pending) > 0 {
		select {
		case <-ctxDone:
			ctxDone = nil
			cancelledByUser = true
			beginCancel()
		case res := <-results:
			delete(pending, res.id)
			if res.err != nil && transferErr == nil {
				transferErr = res.err
				beginCancel()
			}
		case <-cancelC:
			// Do not remove a staging directory while a transfer may still be
			// writing to it. Finish the wait off-thread and clean only after all
			// tracker handles report Stop; the drag worker itself can return now.
			go func() {
				for _, tracker := range trackers {
					_ = tracker.Wait()
				}
				filedrag.DiscardStaged(drag.Dir, 0)
			}()
			if transferErr != nil && !cancelledByUser {
				return transferErr, false
			}
			return context.Canceled, false
		}
	}
	if cancelTimer != nil {
		cancelTimer.Stop()
	}
	if cancelledByUser {
		return context.Canceled, true
	}
	return transferErr, true
}

func (c *Controller) queueSFTPDragState(w *gui.Window, drag *SFTPDrag, err error) {
	if w == nil {
		return
	}
	w.QueueCommand(func(w *gui.Window) {
		c.clearSFTPDragState(w, drag)
		if err != nil && !errors.Is(err, context.Canceled) {
			c.toast(gui.ToastError, "", errtext.Text(err))
		}
	})
}

func (c *Controller) clearSFTPDragState(w *gui.Window, drag *SFTPDrag) {
	if w == nil {
		return
	}
	st := gui.State[State](w)
	if s := st.SFTP[drag.SessionID]; s != nil && s.Drag == drag {
		s.Drag = nil
	}
}

func (c *Controller) logSFTPDragError(message string, err error) {
	if c.logger != nil && err != nil {
		c.logger.Warn(message, zap.Error(err))
	}
}

// nativeSFTPDropBatch gathers the per-path events emitted by WM_DROPFILES
// so the target pane receives one ordered batch and prompts only once.
type nativeSFTPDropBatch struct {
	groups []nativeSFTPDropGroup
	index  map[nativeSFTPDropKey]int
}

type nativeSFTPDropKey struct {
	sessionID string
	remote    bool
}

type nativeSFTPDropGroup struct {
	sessionID string
	remote    bool
	paths     []string
}

func (b *nativeSFTPDropBatch) add(sessionID string, remote bool, paths []string) {
	if b.index == nil {
		b.index = make(map[nativeSFTPDropKey]int)
	}
	key := nativeSFTPDropKey{sessionID: sessionID, remote: remote}
	idx, ok := b.index[key]
	if !ok {
		idx = len(b.groups)
		b.index[key] = idx
		b.groups = append(b.groups, nativeSFTPDropGroup{sessionID: sessionID, remote: remote})
	}
	b.groups[idx].paths = append(b.groups[idx].paths, paths...)
}

// SFTPDropPaths routes paths to the pane that received the drop. During a
// native multi-file drop, callbacks are collected until all synthetic
// EventFileDropped events have been hit-tested, then dispatched together.
func (c *Controller) SFTPDropPaths(w *gui.Window, sessID string, remote bool, paths []string) {
	if w == nil || sessID == "" || len(paths) == 0 {
		return
	}
	c.dropMu.Lock()
	if c.dropBatch != nil {
		c.dropBatch.add(sessID, remote, append([]string(nil), paths...))
		c.dropMu.Unlock()
		return
	}
	c.dropMu.Unlock()
	c.dispatchSFTPDropPaths(w, sessID, remote, append([]string(nil), paths...))
}

func (c *Controller) dispatchSFTPDropPaths(w *gui.Window, sessID string, remote bool, paths []string) {
	if remote {
		c.SFTPUploadLocalPaths(w, sessID, paths)
		return
	}
	c.SFTPCopyLocalPaths(w, sessID, paths)
}

// SFTPExternalDrop queues a batch of native file-drop events on the GUI
// thread. Each event is hit-tested by go-gui at its real window location.
func (c *Controller) SFTPExternalDrop(w *gui.Window, paths []string, x, y float32) {
	if w == nil || len(paths) == 0 {
		return
	}
	batchPaths := append([]string(nil), paths...)
	w.QueueCommand(func(w *gui.Window) {
		batch := &nativeSFTPDropBatch{}
		c.dropMu.Lock()
		c.dropBatch = batch
		c.dropMu.Unlock()

		for _, filename := range batchPaths {
			if filename == "" {
				continue
			}
			// dropPaths already converts WM_DROPFILES physical client pixels
			// to go-gui logical points using the HWND DPI.
			w.EventFn(&gui.Event{Type: gui.EventFileDropped, MouseX: x, MouseY: y, FilePath: filename})
		}

		c.dropMu.Lock()
		if c.dropBatch == batch {
			c.dropBatch = nil
		}
		groups := append([]nativeSFTPDropGroup(nil), batch.groups...)
		c.dropMu.Unlock()
		for _, group := range groups {
			c.dispatchSFTPDropPaths(w, group.sessionID, group.remote, group.paths)
		}
	})
}

// ensureWindowFileDrop hooks the active Win32 window. It must be called on
// the GUI thread; Accept verifies the HWND belongs to the calling thread.
func (c *Controller) ensureWindowFileDrop(w *gui.Window) {
	if w == nil {
		return
	}
	c.mu.Lock()
	if c.fileDropReady || c.win != w {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	ok := filedrag.Accept(func(paths []string, x, y float32) {
		c.SFTPExternalDrop(w, paths, x, y)
	})
	if ok {
		c.mu.Lock()
		if c.win == w {
			c.fileDropReady = true
		}
		c.mu.Unlock()
	}
}

// DrainStagedFiles removes abandoned staging after the data directory is known.
func DrainStagedFiles(userDataDir ...string) { filedrag.CleanStaged(userDataDir...) }
