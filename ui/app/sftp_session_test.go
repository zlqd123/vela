package app

import (
	"io"
	"testing"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
	sshui "github.com/ilaziness/vela/ui/protocol/ssh"
)

type fileSessionProbe struct {
	id             string
	protocol       termio.Protocol
	starts, closes int
}

func (s *fileSessionProbe) ID() string                { return s.id }
func (s *fileSessionProbe) Protocol() termio.Protocol { return s.protocol }
func (s *fileSessionProbe) Label() string             { return "files@example:22" }
func (s *fileSessionProbe) Stdin() io.WriteCloser     { return nil }
func (s *fileSessionProbe) Output() <-chan []byte     { return nil }
func (s *fileSessionProbe) Start(int, int) error      { s.starts++; return nil }
func (s *fileSessionProbe) Resize(int, int) error     { return nil }
func (s *fileSessionProbe) Close() error              { s.closes++; return nil }

func TestFileProtocolAttachUsesFilesWithoutTerminal(t *testing.T) {
	for _, mode := range []termio.Protocol{termio.ProtocolSFTP, termio.ProtocolFTP, termio.ProtocolWebDAV} {
		t.Run(string(mode), func(t *testing.T) { testFileProtocolAttachment(t, mode) })
	}
}

func testFileProtocolAttachment(t *testing.T, mode termio.Protocol) {
	st := &State{ActiveTab: "files", SFTP: make(map[string]*SFTPState), Tabs: []Tab{{ID: "files", Kind: TabSession,
		Panes: []Pane{{Status: TabStatusConnecting}}}}}
	w := newTestWindow(t, st)
	hub := termio.NewHub()
	c := NewController(hub, protocol.NewRegistry(), zap.NewNop())
	sess := &fileSessionProbe{id: "sftp-only", protocol: mode}
	hub.Register(sess)
	req := reconnectReq{bookmarkID: "saved-files", label: "My files"}
	if err := c.attachSession(w, st, sess, paneRef{tabID: "files", pane: 0}, req); err != nil {
		t.Fatal(err)
	}
	tab := st.TabByID("files")
	if sess.starts != 0 || c.TermFor(sess.id) != nil {
		t.Fatal("SFTP attachment constructed or started a terminal")
	}
	if tab.Status != TabStatusConnected || tab.Protocol != mode || !tab.SFTPOpen {
		t.Fatalf("file session not active: %+v", tab)
	}
	if !SFTPControls(tab) || c.SFTPRemoteExecAllowed(sess.id) {
		t.Fatal("SFTP mode must allow file operations and forbid remote commands")
	}
	if tab.OwnerKey != "saved-files" || c.reconnect[paneKey(tab.ID, 0)].bookmarkID != "saved-files" {
		t.Fatal("file attachment lost transfer ownership or bookmark reconnect")
	}
	c.CloseSFTP(w, tab.ID)
	if !tab.SFTPOpen {
		t.Fatal("closing the overlay hid the only view of a file-only connection")
	}
	for _, kind := range []PanelKind{PanelCommands, PanelPerf, PanelTunnel} {
		c.TogglePanel(w, tab.ID, kind)
	}
	if tab.CommandsOpen || tab.PerfOpen || tab.TunnelOpen {
		t.Fatal("file-only connection enabled terminal-only side panel")
	}
	c.TogglePanel(w, tab.ID, PanelTransfer)
	if !tab.TransferOpen || !tab.SFTPOpen {
		t.Fatal("transfer panel should coexist with file-only view")
	}
	c.markDisconnected(w, sess.id)
	if tab.Status != TabStatusDisconnected || tab.SessID != "" || tab.SFTPOpen {
		t.Fatalf("file disconnect did not preserve a reconnectable tab: %+v", tab)
	}
	if sess.closes != 1 {
		t.Fatalf("file handle closed %d times", sess.closes)
	}
	if _, ok := hub.Get(sess.id); ok {
		t.Fatal("file handle remained registered after disconnect")
	}
	if c.reconnect[paneKey(tab.ID, 0)].bookmarkID != "saved-files" {
		t.Fatal("file disconnect lost the bookmark retry")
	}
	c.markDisconnected(w, sess.id)
	if sess.closes != 1 {
		t.Fatal("duplicate disconnect closed an unrelated handle")
	}
}

func TestSFTPActivePaneKeepsFilesVisible(t *testing.T) {
	tab := Tab{Kind: TabSession, Protocol: termio.ProtocolSSH, PerfOpen: true,
		Layout: LayoutSplitH, Panes: []Pane{
			{SessID: "terminal", Protocol: termio.ProtocolSSH, Status: TabStatusConnected},
			{SessID: "files", Protocol: termio.ProtocolSFTP, Status: TabStatusConnected},
		}}
	tab.ActivePane = 1
	tab.SyncActive()
	if !tab.SFTPOpen || tab.PerfOpen || tab.Protocol != termio.ProtocolSFTP {
		t.Fatal("activating file-only pane did not restore its file UI")
	}
	tab.ActivePane = 0
	tab.SyncActive()
	if tab.SFTPOpen || tab.Protocol != termio.ProtocolSSH {
		t.Fatal("switching back to terminal left file-only overlay active")
	}
}

func TestSFTPSessionsStayInDedicatedTabs(t *testing.T) {
	st := &State{ActiveTab: "terminal", SFTP: make(map[string]*SFTPState), Tabs: []Tab{{
		ID: "terminal", Kind: TabSession, Layout: LayoutSplitH, ActivePane: 1,
		Panes: []Pane{{SessID: "ssh", Protocol: termio.ProtocolSSH, Status: TabStatusConnected}, {Status: TabStatusConnecting}},
	}}}
	w := newTestWindow(t, st)
	c := NewController(termio.NewHub(), protocol.NewRegistry(), zap.NewNop())
	sess := &fileSessionProbe{id: "files", protocol: termio.ProtocolSFTP}
	req := reconnectReq{bookmarkID: "file-bookmark"}
	if err := c.attachSession(w, st, sess, paneRef{tabID: "terminal", pane: 1}, req); err != nil {
		t.Fatal(err)
	}
	terminal := st.TabByID("terminal")
	if len(st.Tabs) != 2 || terminal.Layout != LayoutSplitH || terminal.Panes[0].SessID != "ssh" || terminal.Panes[1].Status != TabStatusIdle {
		t.Fatalf("file attachment disturbed terminal splits: %+v", st.Tabs)
	}
	files := st.Active()
	if files.ID == "terminal" || files.Protocol != termio.ProtocolSFTP || len(files.Panes) != 1 || !files.SFTPOpen {
		t.Fatalf("file session not isolated in its own tab: %+v", files)
	}
	fileID := files.ID
	if got := c.paneLoc[sess.id]; got.tabID != fileID || got.pane != 0 {
		t.Fatal("isolated file tab lost its session index")
	}
	c.SetPaneLayout(w, fileID, LayoutSplitH)
	if files.Layout != LayoutSingle || len(files.Panes) != 1 {
		t.Fatal("file-only tab accepted terminal splitting")
	}
	c.MovePaneTo(st, fileID, 0, "terminal", 1)
	if files.SessID != sess.id || terminal.Panes[1].SessID != "" {
		t.Fatal("drag merged file-only connection into terminal splits")
	}
	// Connecting file bookmarks must also reject splitting before attachment.
	files.Panes[0].SessID = ""
	files.Panes[0].Status = TabStatusConnecting
	files.SyncActive()
	c.SetPaneLayout(w, fileID, LayoutSplitH)
	if files.Layout != LayoutSingle || len(files.Panes) != 1 {
		t.Fatal("connecting file-only bookmark accepted terminal splitting")
	}
}

func TestSFTPCancelledDialClosesRegisteredHandle(t *testing.T) {
	hub := termio.NewHub()
	c := NewController(hub, protocol.NewRegistry(), zap.NewNop())
	sess := &fileSessionProbe{id: "cancelled", protocol: termio.ProtocolSFTP}
	hub.Register(sess)
	c.discardDialSession(sess)
	if sess.closes != 1 {
		t.Fatal("cancelled dial did not close its transport handle")
	}
	if _, ok := hub.Get(sess.id); ok {
		t.Fatal("cancelled dial remained in Hub")
	}
	c.discardDialSession(nil)
}

func TestSFTPPreparationAndQuickReconnectIdentity(t *testing.T) {
	c := NewController(termio.NewHub(), protocol.NewRegistry(), zap.NewNop())
	files := &fileSessionProbe{id: "files", protocol: termio.ProtocolSFTP}
	if err := c.prepareFileSession(files, "owner"); err == nil {
		t.Fatal("SFTP dial reported success without a configured file manager")
	}
	ssh := &fileSessionProbe{id: "terminal", protocol: termio.ProtocolSSH}
	if err := c.prepareFileSession(ssh, "owner"); err != nil || ssh.starts != 0 {
		t.Fatal("SSH handshake should not require the SFTP subsystem")
	}
	req := reconnectReq{draft: protocol.Draft{Protocol: termio.ProtocolSFTP,
		Payload: sshui.Payload{Host: "files.example", User: "only-files", Port: 22}}}
	if got := c.sftpOwnerKey(req); got != "only-files@files.example:22" {
		t.Fatalf("file-only reconnect queue owner=%q", got)
	}
}
