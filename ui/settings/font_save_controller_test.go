package settings

import (
	"context"
	"io"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-term/term"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/protocol"
)

// Build real controller/Term instances through public protocol APIs without a
// network, shell, database, or config.Load. Native cleanup is confined to cfg's
// t.TempDir, and the mock stream blocks until the terminal is closed.
func newFontSaveController(t *testing.T, cfg *config.Config) (*app.Controller, func(string) *term.Term) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	registry := protocol.NewRegistry()
	connector := fontSaveConnector{}
	registry.Register(protocol.Entry{Protocol: connector.Protocol(), Enabled: true, Connect: connector})
	ctrl := app.NewController(termio.NewHub(), registry, nil)
	ctrl.SetBookmarkDial(app.BookmarkDialDeps{Store: &config.Store{Config: cfg}})
	mainState := &app.State{}
	mainWin := gui.NewTestWindow(t, gui.WindowCfg{Width: 640, Height: 360, State: mainState})
	ctrl.SetWindow(mainWin)
	var current *term.Term
	mainWin.SetView(func(w *gui.Window) gui.View {
		if current != nil {
			return current.View(w)
		}
		return gui.Text(gui.TextCfg{Text: "font test", Sizing: gui.FillFill})
	})
	return ctrl, func(id string) *term.Term {
		t.Helper()
		mainState.Tabs = append(mainState.Tabs, app.Tab{ID: id, Kind: app.TabConnect})
		mainState.ActiveTab = id
		ctrl.Connect(protocol.Draft{Protocol: connector.Protocol(), Payload: id})
		deadline := time.Now().Add(5 * time.Second)
		for ctrl.TermFor(id) == nil && time.Now().Before(deadline) {
			runtime.Gosched()
			mainWin.FrameFn()
		}
		current = ctrl.TermFor(id)
		if current == nil {
			t.Fatalf("mock terminal %s was not attached", id)
		}
		tm := current
		t.Cleanup(func() { _ = tm.Close() })
		return current
	}
}

type fontSaveConnector struct{}

func (fontSaveConnector) Protocol() termio.Protocol                  { return termio.Protocol("font-test") }
func (fontSaveConnector) Test(context.Context, protocol.Draft) error { return nil }
func (fontSaveConnector) Connect(_ context.Context, draft protocol.Draft) (termio.Session, error) {
	return &fontSaveSession{id: draft.Payload.(string), output: make(chan []byte)}, nil
}

type fontSaveSession struct {
	id     string
	output chan []byte
	once   sync.Once
}

func (s *fontSaveSession) ID() string                  { return s.id }
func (s *fontSaveSession) Protocol() termio.Protocol   { return fontSaveConnector{}.Protocol() }
func (s *fontSaveSession) Label() string               { return s.id }
func (s *fontSaveSession) Stdin() io.WriteCloser       { return fontSaveSink{} }
func (s *fontSaveSession) Output() <-chan []byte       { return s.output }
func (s *fontSaveSession) Start(cols, rows int) error  { return nil }
func (s *fontSaveSession) Resize(cols, rows int) error { return nil }
func (s *fontSaveSession) Close() error {
	s.once.Do(func() { close(s.output) })
	return nil
}

type fontSaveSink struct{}

func (fontSaveSink) Write(b []byte) (int, error) { return len(b), nil }
func (fontSaveSink) Close() error                { return nil }
