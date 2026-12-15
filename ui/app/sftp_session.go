package app

import (
	"errors"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
)

// prepareFileSession opens the subsystem before a dial is reported successful.
// It runs with the other network work, never on the GUI thread.
func (c *Controller) prepareFileSession(sess termio.Session, ownerKey string) error {
	if sess == nil || !termio.IsFileProtocol(sess.Protocol()) {
		return nil
	}
	mgr := c.SFTPManager()
	if mgr == nil {
		return errors.New("SFTP manager is not configured")
	}
	var err error
	if remote, ok := sess.(interface{ RemoteFiles() remotefs.Client }); ok {
		err = mgr.AttachRemote(sess.ID(), ownerKey, remote.RemoteFiles())
	} else if sess.Protocol() == termio.ProtocolSFTP {
		err = mgr.ConnectFilesOnly(sess.ID(), ownerKey)
	} else {
		err = errors.New("file session does not expose a remote client")
	}
	if err != nil {
		c.logger.Warn("file connection setup failed", zap.String("protocol", string(sess.Protocol())), zap.String("session", sess.ID()), zap.Error(err))
		return err
	}
	return nil
}

// A cancelled or superseded dial may already own an SFTP subsystem. Close it
// before the SSH handle so it cannot outlive its tab or leave transfer owners.
func (c *Controller) discardDialSession(sess termio.Session) {
	if sess == nil {
		return
	}
	if termio.IsFileProtocol(sess.Protocol()) {
		if mgr := c.SFTPManager(); mgr != nil {
			mgr.CloseSession(sess.ID())
		}
	}
	_ = sess.Close()
	c.hub.Unregister(sess.ID())
}

// attachFileSession binds a transport handle to the existing file UI without
// constructing go-term or starting an interactive SSH channel.
func (c *Controller) attachFileSession(w *gui.Window, st *State, sess termio.Session, target paneRef, req reconnectReq) error {
	tab, idx, err := c.resolvePaneTarget(st, target)
	if err != nil {
		return err
	}
	if len(tab.Panes) > 1 {
		// A file panel occupies the whole tab. If a terminal split was
		// selected before the dial completed, preserve its other sessions
		// and place this file connection in a separate single-pane tab.
		follow := st.ActiveTab == tab.ID
		c.cancelDial(paneKey(tab.ID, idx))
		tab.Panes[idx] = Pane{Status: TabStatusIdle}
		tab.SyncActive()
		tab, idx, err = c.resolvePaneTarget(st, paneRef{pane: -1})
		if err != nil {
			return err
		}
		if follow {
			st.ActiveTab = tab.ID
		}
	}
	label := req.label
	if label == "" {
		label = sess.Label()
	}
	tab.Panes[idx] = Pane{
		SessID: sess.ID(), Status: TabStatusConnected, Label: label,
		Protocol: sess.Protocol(), BookmarkID: req.bookmarkID,
		OwnerKey: c.sftpOwnerKey(req),
	}
	tab.Kind = TabSession
	tab.Draft = protocol.Draft{}
	tab.ActivePane = idx
	tab.SFTPOpen = true
	tab.PerfOpen = false
	tab.TunnelOpen = false
	tab.CommandsOpen = false
	tab.TransferOpen = false
	tab.SyncActive()
	c.mu.Lock()
	c.reconnect[paneKey(tab.ID, idx)] = req
	c.paneLoc[sess.ID()] = paneRef{tabID: tab.ID, pane: idx}
	c.mu.Unlock()

	c.OpenSFTP(w, tab.ID)
	if mgr := c.SFTPManager(); mgr != nil {
		var transportDone <-chan struct{}
		if observable, ok := sess.(interface{ Done() <-chan struct{} }); ok {
			transportDone = observable.Done()
		}
		fileDone := make(chan struct{})
		go func() {
			_ = mgr.Wait(sess.ID())
			close(fileDone)
		}()
		go func() {
			select {
			case <-transportDone:
			case <-fileDone:
			}
			w.QueueCommand(func(w *gui.Window) {
				if !w.CloseRequested() {
					c.markDisconnected(w, sess.ID())
				}
			})
		}()
	}
	return nil
}

// File sessions render one full-tab file browser and cannot occupy terminal splits.
func tabHasFileSession(tab *Tab) bool {
	if termio.IsFileProtocol(tab.Protocol) {
		return true
	}
	for _, pane := range tab.Panes {
		if termio.IsFileProtocol(pane.Protocol) {
			return true
		}
	}
	return false
}

// Remote file commands are available only with an SSH terminal connection.
// File-only sessions retain SFTP operations and never try an exec channel.
func (c *Controller) SFTPRemoteExecAllowed(sessID string) bool {
	if c == nil || c.hub == nil {
		return true
	}
	if sess, ok := c.hub.Get(sessID); ok {
		return sess.Protocol() == termio.ProtocolSSH
	}
	return true
}
