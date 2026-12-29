package filesui

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
)

type formBus struct {
	win       *gui.Window
	busy      bool
	saved     []bookmark.Bookmark
	connected []protocol.Draft
	tested    []protocol.Draft
}

func (b *formBus) Window() *gui.Window              { return b.win }
func (b *formBus) Connect(d protocol.Draft)         { b.connected = append(b.connected, d) }
func (b *formBus) Test(d protocol.Draft)            { b.tested = append(b.tested, d) }
func (b *formBus) SaveBookmark(d bookmark.Bookmark) { b.saved = append(b.saved, d) }
func (b *formBus) SetStatus(string)                 {}
func (b *formBus) Busy() (bool, string)             { return b.busy, "connect" }
func (b *formBus) NoteActivity()                    {}

func TestFileFormsPreserveDraftAndDisableActions(t *testing.T) {
	for _, mode := range []termio.Protocol{termio.ProtocolFTP, termio.ProtocolWebDAV} {
		t.Run(string(mode), func(t *testing.T) {
			e := Entry(mode, termio.NewHub())
			d := e.NewDraft()
			p := d.Payload.(*Payload)
			wantPort := 80
			if mode == termio.ProtocolFTP {
				wantPort = 21
			}
			if !e.Enabled || e.Connect.Protocol() != mode || p.Port != wantPort {
				t.Fatal("invalid file entry")
			}
			p.Host, p.User, p.Password = "files.example.test", "alice", "secret"
			if mode == termio.ProtocolWebDAV {
				p.Host = "https://files.example.test/dav/"
			}
			bus := &formBus{}
			w := gui.NewTestWindow(t, gui.WindowCfg{Width: 640, Height: 720})
			bus.win = w
			w.SetView(func(*gui.Window) gui.View { return Form(bus, &d) })
			w.TestRender(nil)
			for _, id := range []string{"files-save", "files-test", "files-connect"} {
				if err := w.TestClick(id); err != nil {
					t.Fatal(err)
				}
			}
			if len(bus.saved) != 1 || len(bus.tested) != 1 || len(bus.connected) != 1 {
				t.Fatal("file form action did not dispatch")
			}
			got := bus.saved[0]
			endpoint := p.endpoint(mode)
			if got.Protocol != string(mode) || got.Host != endpoint.Host || got.Port != endpoint.Port || got.User != endpoint.User || got.Password != p.Password || got.ProxyMode != "none" || got.PrivateKey != "" || got.ProxyJumpID != "" {
				t.Fatal("saved draft contains incorrect file settings")
			}
			if bus.tested[0].Payload != p || bus.connected[0].Payload != p {
				t.Fatal("connection draft was replaced")
			}
			bus.busy = true
			w.TestRender(nil)
			for _, id := range []string{"files-save", "files-test", "files-connect"} {
				_ = w.TestClick(id)
			}
			if len(bus.saved) != 1 || len(bus.tested) != 1 || len(bus.connected) != 1 {
				t.Fatal("busy form dispatched an action")
			}
		})
	}
}
