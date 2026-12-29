package shell_test

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/shell"
)

// TestSFTPStageGeometry renders the actual shell so a terminal hidden under
// files, a covered transfer queue, or leaked tool buttons fail together.
func TestSFTPStageGeometry(t *testing.T) {
	i18n.SetLanguage("en")
	for _, mode := range []termio.Protocol{termio.ProtocolSFTP, termio.ProtocolFTP, termio.ProtocolWebDAV} {
		for _, width := range []int{1100, 1440} {
			for _, queue := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/queue=%v", mode, width, queue), func(t *testing.T) {
					files := &app.SFTPState{
						Status:   app.SFTPReady,
						LocalDir: "/local", LocalInput: "/local",
						RemoteDir: "/srv", RemoteInput: "/srv",
						LocalSelected: map[string]bool{}, RemoteSelected: map[string]bool{},
						LocalEntries:  []localfs.Entry{{Name: "upload.txt", Path: "/local/upload.txt", Size: 2048}},
						RemoteEntries: []sftp.FileInfo{{Name: "download.txt", Mode: "-rw-r--r--", Size: 4096}},
					}
					st := &app.State{
						ActiveTab: "sftp",
						Tabs: []app.Tab{{ID: "sftp", Kind: app.TabSession, Title: string(mode) + " files", SessID: "s1", Status: app.TabStatusConnected, Protocol: mode,
							// Stale terminal-only flags must never leak panels into file mode.
							CommandsOpen: true, PerfOpen: true, TunnelOpen: true, TransferOpen: queue,
						}},
						SFTP: map[string]*app.SFTPState{"s1": files},
					}
					ctrl := &app.Controller{}
					w := gui.NewTestWindow(t, gui.WindowCfg{Width: width, Height: 720, State: st, OnInit: func(win *gui.Window) {
						win.SetView(func(win *gui.Window) gui.View { return shell.Root(win, ctrl, shell.Chrome{}) })
					}})
					out := filepath.Join(t.TempDir(), "sftp.png")
					if dir := os.Getenv("VELA_SFTP_PREVIEW_DIR"); dir != "" {
						out = filepath.Join(dir, fmt.Sprintf("%s-%d-queue-%v.png", mode, width, queue))
					}
					if err := soft.RenderToPNG(w, 2, out); err != nil {
						t.Fatal(err)
					}
					root := w.TestRender(nil)
					lookup := func(leaf string) *gui.Layout {
						t.Helper()
						for _, id := range w.ResolveID(leaf) {
							if ly, ok := root.FindByID(id); ok && ly.Shape != nil {
								return ly
							}
						}
						t.Fatalf("missing layout %q", leaf)
						return nil
					}
					absent := func(leaf string) {
						t.Helper()
						for _, id := range w.ResolveID(leaf) {
							if _, ok := root.FindByID(id); ok {
								t.Errorf("pure SFTP contains %q", leaf)
							}
						}
					}
					closeTo := func(name string, got, want float32) {
						t.Helper()
						if math.Abs(float64(got-want)) > 1 {
							t.Errorf("%s=%.1f, want %.1f", name, got, want)
						}
					}
					for _, leaf := range []string{"tool-commands", "tool-sftp", "tool-perf", "tool-tunnel", "pane-cell-sftp-0", "term-ctx-pane-cell-sftp-0", "commands-panel-sftp", "perf-panel-sftp", "tunnel-panel-sftp", "sftp-close", "tipbtn-sftp-close"} {
						absent(leaf)
					}
					panel, rail := lookup(app.SFTPPanelID).Shape, lookup("tool-rail").Shape
					transferButton := lookup("tool-transfer").Shape
					if transferButton.Width <= 0 || transferButton.Height <= 0 {
						t.Fatal("transfer button has no visible area")
					}
					closeTo("panel left", panel.X, 31)
					closeTo("panel bottom", panel.Y+panel.Height, 720)
					closeTo("rail bottom", rail.Y+rail.Height, 720)
					closeTo("rail width", rail.Width, 30)
					closeTo("panel/rail top", panel.Y, rail.Y)
					end := panel.X + panel.Width
					if queue {
						transfers := lookup("transfer-panel-sftp").Shape
						closeTo("file/transfer edge", end, transfers.X)
						// Upstream's shared end-side SidePanel draws a 1px frame, so the
						// docked transfer panel is inset one pixel top and bottom.
						closeTo("transfer top", transfers.Y, panel.Y+1)
						closeTo("transfer height", transfers.Height, panel.Height-2)
						closeTo("transfer width", transfers.Width, 360)
						end = transfers.X + transfers.Width
						t.Logf("transfers x=%.1f y=%.1f w=%.1f h=%.1f", transfers.X, transfers.Y, transfers.Width, transfers.Height)
					} else {
						absent("transfer-panel-sftp")
					}
					closeTo("stage right", end+1, rail.X)
					local, remote := lookup("sftp-pane-local").Shape, lookup("sftp-pane-remote").Shape
					closeTo("equal file pane widths", local.Width, remote.Width)
					closeTo("file pane heights", local.Height, remote.Height)
					if local.Height < panel.Height-20 || local.Width < 260 {
						t.Errorf("file area collapsed: %.1fx%.1f in %.1fx%.1f panel", local.Width, local.Height, panel.Width, panel.Height)
					}
					t.Logf("files x=%.1f y=%.1f w=%.1f h=%.1f; local/remote widths=%.1f/%.1f; rail x=%.1f; PNG %s", panel.X, panel.Y, panel.Width, panel.Height, local.Width, remote.Width, rail.X, out)
					x, y := transferButton.X+transferButton.Width/2, transferButton.Y+transferButton.Height/2
					w.EventFn(&gui.Event{Type: gui.EventMouseDown, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y})
					w.EventFn(&gui.Event{Type: gui.EventMouseUp, MouseButton: gui.MouseLeft, MouseX: x, MouseY: y})
					// Upstream's tool SidePanel slides open; let the 260ms tween settle
					// before asserting the newly opened queue is laid out.
					w.TestStep(0)
					_ = w.TestRender(nil)
					w.TestStep(400 * time.Millisecond)
					root = w.TestRender(nil)
					if st.Tabs[0].TransferOpen == queue {
						t.Fatal("transfer rail button did not toggle the queue")
					}
					lookup(app.SFTPPanelID)
					if queue {
						absent("transfer-panel-sftp")
					} else {
						lookup("transfer-panel-sftp")
					}
				})
			}
		}
	}
}
