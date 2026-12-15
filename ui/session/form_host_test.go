package session

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/protocol"
	filesui "github.com/ilaziness/vela/ui/protocol/files"
	sshui "github.com/ilaziness/vela/ui/protocol/ssh"
)

func formHostTestWindow(t *testing.T, mode termio.Protocol, widths ...int) (*gui.Window, *app.Tab) {
	t.Helper()
	width := 800
	if len(widths) > 0 {
		width = widths[0]
	}
	reg := protocol.NewRegistry()
	hub := termio.NewHub()
	reg.Register(sshui.Entry(nil, hub, nil, nil))
	reg.Register(sshui.SFTPEntry(nil, hub, nil, nil))
	reg.Register(filesui.Entry(termio.ProtocolFTP, hub))
	reg.Register(filesui.Entry(termio.ProtocolWebDAV, hub))
	reg.Register(protocol.Entry{Protocol: termio.ProtocolSerial, Enabled: true,
		NewDraft: func() protocol.Draft { return protocol.Draft{Protocol: termio.ProtocolSerial, Payload: "serial"} },
		Form: func(protocol.Bus, *protocol.Draft) gui.View {
			return gui.Label("serial form", gui.CurrentTheme().TextStyleBody)
		},
	})
	st := &app.State{ActiveTab: "connect", Tabs: []app.Tab{{ID: "connect", Kind: app.TabConnect, Protocol: mode}}}
	tab := st.TabByID("connect")
	tab.Draft = protocol.Draft{Protocol: mode, Payload: &sshui.Payload{Host: "files.example.test", Port: 2222, User: "alice", Password: "saved-password", KeyPath: "id_ed25519", KeyPassword: "key-password", CertPath: "id_ed25519-cert.pub"}}
	if mode == termio.ProtocolFTP || mode == termio.ProtocolWebDAV {
		e, _ := reg.Get(mode)
		tab.Draft = e.NewDraft()
	}
	ctrl := app.NewController(hub, reg, nil)
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: width, Height: 720, State: st})
	w.SetView(func(win *gui.Window) gui.View { return FormHost(win, ctrl, tab) })
	return w, tab
}

func clickConnectionMethod(t *testing.T, w *gui.Window, index int) {
	t.Helper()
	// Segment option IDs are a public go-gui ScopeIDN convention.
	id := gui.ScopeIDN("connect-proto-connect", "opt", index)
	if err := w.TestClick(id); err != nil {
		t.Fatalf("select connection method %d: %v", index, err)
	}
	w.TestRender(nil)
}

func TestFormHostKeepsSSHCredentialsWhenSwitchingSFTP(t *testing.T) {
	w, tab := formHostTestWindow(t, "")
	root := w.TestRender(nil)
	if tab.Protocol != termio.ProtocolSSH || tab.Draft.Protocol != termio.ProtocolSSH {
		t.Fatal("a new connection must default to SSH")
	}
	if _, ok := findID(root, "connect-play-recording-connect"); !ok {
		t.Fatal("SSH recording action missing")
	}
	original := tab.Draft.Payload.(*sshui.Payload)
	want := *original
	for _, index := range []int{1, 0, 1} {
		clickConnectionMethod(t, w, index)
		mode := termio.ProtocolSSH
		if index == 1 {
			mode = termio.ProtocolSFTP
		}
		if tab.Protocol != mode || tab.Draft.Protocol != mode || tab.Draft.Payload != original || *original != want {
			t.Fatalf("switch to %s discarded credentials", mode)
		}
		root = w.TestRender(nil)
		if _, exists := findID(root, "connect-play-recording-connect"); exists != (mode == termio.ProtocolSSH) {
			t.Fatalf("recording action present=%v for %s", exists, mode)
		}
	}
	clickConnectionMethod(t, w, 4)
	if tab.Protocol != termio.ProtocolSerial || tab.Draft.Protocol != termio.ProtocolSerial || tab.Draft.Payload != "serial" {
		t.Fatal("serial connection is no longer selectable")
	}
	clickConnectionMethod(t, w, 0)
	p, ok := tab.Draft.Payload.(*sshui.Payload)
	if !ok || p.Port != 22 || p.Host != "" {
		t.Fatal("returning from serial must create a fresh SSH draft")
	}
}

func TestFormHostConnectionMethodGeometryAndPreview(t *testing.T) {
	previous := i18n.Language()
	i18n.SetLanguage("zh-CN")
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	dir := os.Getenv("VELA_CONNECTION_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{640, 800} {
		var switchY float32 = -1
		for _, mode := range []termio.Protocol{termio.ProtocolSSH, termio.ProtocolSFTP, termio.ProtocolFTP, termio.ProtocolWebDAV, termio.ProtocolSerial} {
			w, _ := formHostTestWindow(t, mode, width)
			png := filepath.Join(dir, "connection-"+string(mode)+"-"+strconv.Itoa(width)+".png")
			if err := soft.RenderToPNG(w, 2, png); err != nil {
				t.Fatal(err)
			}
			root := w.TestRender(nil)
			ids := []string{"connect-proto-connect"}
			if isSSHMethod(mode) {
				ids = append(ids, "ssh-host", "ssh-port", "ssh-user", "ssh-pass", "ssh-test", "ssh-connect", "ssh-save")
			}
			if mode == termio.ProtocolFTP || mode == termio.ProtocolWebDAV {
				ids = append(ids, "files-host", "files-port", "files-user", "files-pass", "files-test", "files-connect", "files-save")
			}
			for _, option := range []termio.Protocol{termio.ProtocolSSH, termio.ProtocolSFTP, termio.ProtocolFTP, termio.ProtocolWebDAV, termio.ProtocolSerial} {
				if !hasText(root, protocolLabel(option)) {
					t.Fatalf("missing %s option", option)
				}
			}
			if _, exists := findID(root, "connect-play-recording-connect"); exists == termio.IsFileProtocol(mode) {
				t.Fatalf("%s recording action availability=%v", mode, exists)
			}
			for _, id := range ids {
				node, ok := findID(root, id)
				if !ok || node.Shape == nil {
					t.Fatalf("missing %s", id)
				}
				s := node.Shape
				if s.Width <= 0 || s.Height <= 0 || s.X < 0 || s.Y < 0 || s.X+s.Width > float32(width) || s.Y+s.Height > 720 {
					t.Fatalf("invalid %s bounds: %+v", id, s)
				}
				if id == "connect-proto-connect" {
					if switchY >= 0 && math.Abs(float64(s.Y-switchY)) > 0.5 {
						t.Fatal("protocol selector jumps between methods")
					}
					switchY = s.Y
				}
				t.Logf("%s/%d %s x=%.1f y=%.1f w=%.1f h=%.1f", mode, width, id, s.X, s.Y, s.Width, s.Height)
			}
			t.Logf("preview=%s", png)
		}
	}
}
