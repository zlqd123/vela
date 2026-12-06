package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"
	"github.com/go-gui-org/go-term/term"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/fonts"
)

func TestTerminalFontConfigUpdatesOpenAndNewTerminals(t *testing.T) {
	previousTheme := gui.CurrentTheme()
	t.Cleanup(func() { gui.SetTheme(previousTheme) })
	cfg := config.Default()
	cfg.General.FontSize = 14
	cfg.Terminal.FontSize = 14
	fonts.Apply(cfg)
	c := NewController(nil, nil, nil)
	st := &State{}
	win := gui.NewTestWindow(t, gui.WindowCfg{Width: 640, Height: 360, State: st})
	// Set the owner directly: SetWindow also schedules unrelated native hooks.
	c.win = win
	var active *term.Term
	var viewFont float32
	win.SetView(func(w *gui.Window) gui.View {
		viewFont = active.FontSize()
		captionStyle := gui.CurrentTheme().TextStyleBody
		captionStyle.Size = viewFont
		return gui.Column(gui.ContainerCfg{ID: "font-live-pane", Sizing: gui.FillFill, Content: []gui.View{
			gui.Text(gui.TextCfg{ID: "font-live-caption", Text: fmt.Sprintf("Terminal font %.0f", active.FontSize()), TextStyle: captionStyle, Sizing: gui.FillFit}),
			active.View(w),
		}})
	})
	open := func(id string) *term.Term {
		t.Helper()
		st.Tabs = append(st.Tabs, Tab{ID: id, Kind: TabConnect})
		sess := &fontSession{id: id, output: make(chan []byte, 1)}
		sess.output <- []byte("Vela terminal font regression\r\n0123456789 abcdefghijklmnopqrstuvwxyz\r\nExisting SSH/serial pane stays connected.\r\n")
		if err := c.attachSession(win, st, sess, paneRef{tabID: id, pane: -1}, reconnectReq{}); err != nil {
			t.Fatal(err)
		}
		tm := c.TermFor(id)
		t.Cleanup(func() { _ = tm.Close() })
		return tm
	}
	active = open("already-open")
	c.terms["empty-slot"] = nil // closing panes must not break propagation.
	renderLiveTerminal(t, win, active, "term-14")
	oldRows, oldCols := active.Rows(), active.Cols()
	if oldRows <= 0 || oldCols <= 0 {
		t.Fatalf("terminal has no measured cells: %dx%d", oldCols, oldRows)
	}
	active.SetFontSize(30) // persisted font must supersede a runtime zoom.
	for _, size := range []int{18, 22} {
		cfg.Terminal.FontSize = size
		c.SetTermConfig(cfg.Terminal)
		for id, tm := range c.terms {
			if tm != nil && tm.FontSize() != float32(size) {
				t.Fatalf("existing %s font=%.1f want=%d after one update", id, tm.FontSize(), size)
			}
		}
		active = c.TermFor("already-open")
		win.FrameFn() // must rebuild without a test-forced refresh.
		if viewFont != float32(size) {
			t.Fatalf("normal frame did not refresh open terminal: %.1f want=%d", viewFont, size)
		}
		renderLiveTerminal(t, win, active, fmt.Sprintf("term-open-%d", size))
		rows, cols := active.Rows(), active.Cols()
		if rows >= oldRows || cols >= oldCols {
			t.Fatalf("new font did not remeasure open terminal cells: %dx%d -> %dx%d", oldCols, oldRows, cols, rows)
		}
		oldRows, oldCols = rows, cols
		active = open(fmt.Sprintf("new-%d", size))
		if got := active.FontSize(); got != float32(size) {
			t.Fatalf("new terminal font=%.1f want=%d", got, size)
		}
		renderLiveTerminal(t, win, active, fmt.Sprintf("term-new-%d", size))
		if active.Rows() != rows || active.Cols() != cols {
			t.Fatalf("open/new geometry differs at %dpt: open=%dx%d new=%dx%d", size, cols, rows, active.Cols(), active.Rows())
		}
	}
}

func renderLiveTerminal(t *testing.T, win *gui.Window, tm *term.Term, name string) {
	t.Helper()
	dir := os.Getenv("VELA_FONT_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, name+".png")
	// go-term draws the new font immediately, but debounces PTY/grid resize
	// by 50ms. Let that existing timer settle before measuring its public grid.
	if _, err := soft.RenderToImage(win, 2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	win.FrameFn()
	if err := soft.RenderToPNG(win, 2, png); err != nil {
		t.Fatal(err)
	}
	root := win.TestRender(nil)
	ids := win.ResolveID("font-live-pane")
	if len(ids) != 1 {
		t.Fatalf("pane IDs=%v", ids)
	}
	ly, ok := root.FindByID(ids[0])
	if !ok || ly.Shape == nil {
		t.Fatal("terminal pane layout missing")
	}
	t.Logf("%s font=%.1f cols=%d rows=%d pane x=%.1f y=%.1f w=%.1f h=%.1f PNG=%s", name,
		tm.FontSize(), tm.Cols(), tm.Rows(), ly.Shape.X, ly.Shape.Y, ly.Shape.Width, ly.Shape.Height, png)
}

type fontSession struct {
	id     string
	output chan []byte
	once   sync.Once
}

func (s *fontSession) ID() string                  { return s.id }
func (s *fontSession) Protocol() termio.Protocol   { return termio.Protocol("ssh") }
func (s *fontSession) Label() string               { return "font test" }
func (s *fontSession) Stdin() io.WriteCloser       { return fontSink{} }
func (s *fontSession) Output() <-chan []byte       { return s.output }
func (s *fontSession) Start(cols, rows int) error  { return nil }
func (s *fontSession) Resize(cols, rows int) error { return nil }
func (s *fontSession) Close() error {
	s.once.Do(func() { close(s.output) })
	return nil
}

type fontSink struct{}

func (fontSink) Write(b []byte) (int, error) { return len(b), nil }
func (fontSink) Close() error                { return nil }
