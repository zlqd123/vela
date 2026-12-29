package sshui

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
)

type formTestBus struct {
	win       *gui.Window
	saved     []bookmark.Bookmark
	connected []protocol.Draft
	tested    []protocol.Draft
}

func (b *formTestBus) Window() *gui.Window              { return b.win }
func (b *formTestBus) Connect(d protocol.Draft)         { b.connected = append(b.connected, d) }
func (b *formTestBus) Test(d protocol.Draft)            { b.tested = append(b.tested, d) }
func (b *formTestBus) SetStatus(string)                 {}
func (b *formTestBus) Busy() (bool, string)             { return false, "" }
func (b *formTestBus) NoteActivity()                    {}
func (b *formTestBus) SaveBookmark(v bookmark.Bookmark) { b.saved = append(b.saved, v) }

func TestFormSavesSelectedConnectionMethod(t *testing.T) {
	for _, mode := range []termio.Protocol{termio.ProtocolSSH, termio.ProtocolSFTP} {
		t.Run(string(mode), func(t *testing.T) {
			p := &Payload{Host: "files.example.test", Port: 2222, User: "alice", Password: "secret", KeyPath: "key", KeyPassword: "passphrase", CertPath: "cert"}
			draft := protocol.Draft{Protocol: mode, Payload: p}
			bus := &formTestBus{}
			w := gui.NewTestWindow(t, gui.WindowCfg{Width: 640, Height: 640})
			bus.win = w
			w.SetView(func(*gui.Window) gui.View { return Form(bus, &draft) })
			w.TestRender(nil)
			for _, id := range []string{"ssh-save", "ssh-test", "ssh-connect"} {
				if err := w.TestClick(id); err != nil {
					t.Fatalf("click %s: %v", id, err)
				}
			}
			if len(bus.saved) != 1 {
				t.Fatalf("saved bookmarks = %d", len(bus.saved))
			}
			got := bus.saved[0]
			if got.Protocol != string(mode) || got.Host != p.Host || got.Port != p.Port || got.User != p.User || got.Password != p.Password || got.PrivateKey != p.KeyPath || got.PrivateKeyPassword != p.KeyPassword || got.Certificate != p.CertPath {
				t.Fatalf("bookmark credentials or mode changed: protocol=%s host=%s port=%d user=%s", got.Protocol, got.Host, got.Port, got.User)
			}
			if len(bus.connected) != 1 || bus.connected[0].Protocol != mode || bus.connected[0].Payload != p {
				t.Fatal("Connect lost the selected mode or payload")
			}
			if len(bus.tested) != 1 || bus.tested[0].Protocol != mode || bus.tested[0].Payload != p {
				t.Fatal("Test lost the selected mode or payload")
			}
		})
	}
}

func TestEntriesUseSharedCredentialsAndDefaultSSH(t *testing.T) {
	for _, e := range []protocol.Entry{Entry(nil, nil, nil, nil), SFTPEntry(nil, nil, nil, nil)} {
		d := e.NewDraft()
		p, ok := d.Payload.(*Payload)
		if !ok || p.Port != 22 || d.Protocol != e.Protocol || e.Connect.Protocol() != e.Protocol || !e.Enabled || e.Form == nil {
			t.Fatalf("invalid entry for %s", e.Protocol)
		}
	}
	if got := NewConnector(nil, nil, nil, nil).Protocol(); got != termio.ProtocolSSH {
		t.Fatalf("default method = %s", got)
	}
}
