package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/ui/fonts"
)

// Exercise input and the actual asynchronous save callback, with an in-memory
// Store: no config.Load, user database, SSH connection, or real user data.
func TestGeneralFontSaveAppliesOnceAndTwice(t *testing.T) {
	previousTheme, previousLanguage := gui.CurrentTheme(), i18n.Language()
	t.Cleanup(func() { gui.SetTheme(previousTheme); i18n.SetLanguage(previousLanguage) })
	i18n.SetLanguage("en")
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	cfg.General.FontSize = 14
	fonts.Apply(cfg)
	d := &Deps{Store: &config.Store{Config: cfg}}
	st := &State{General: cfg.General, ActiveNav: navGeneral, loaded: true}
	win := gui.NewTestWindow(t, gui.WindowCfg{Width: 960, Height: 900, State: st,
		OnInit: func(w *gui.Window) {
			w.SetView(func(w *gui.Window) gui.View { return Root(w, d) })
		},
	})
	// A second existing window must rebuild its dynamic theme roles as well.
	var otherObservedSize float32
	other := gui.NewTestWindow(t, gui.WindowCfg{Width: 460, Height: 240,
		OnInit: func(w *gui.Window) {
			w.SetView(func(*gui.Window) gui.View {
				otherObservedSize = gui.CurrentTheme().TextStyleBody.Size
				return gui.Text(gui.TextCfg{ID: "live-font-label", Text: "Existing window font", TextStyle: gui.CurrentTheme().TextStyleBody, Sizing: gui.FitFit})
			})
		},
	})
	base := renderFontSaveGeometry(t, other, "ui-14", "live-font-label")
	for _, size := range []int{18, 22} {
		replaceSettingInput(t, win, "settings-font-size", strconv.Itoa(size))
		if got := st.General.FontSize; got != size {
			t.Fatalf("one input should set draft to %d, got %d", size, got)
		}
		clickSetting(t, win, "settings-general-save")
		waitSettingSave(t, win, st)
		if got := cfg.General.FontSize; got != size {
			t.Fatalf("one save persisted size %d, want %d", got, size)
		}
		if got := win.Theme().TextStyleDef.Size; got != float32(size) {
			t.Fatalf("saved window theme size %.1f, want %d", got, size)
		}
		other.FrameFn() // backend frame; Update/TestRender would force a rebuild.
		if otherObservedSize != other.Theme().TextStyleBody.Size {
			t.Fatalf("existing window did not rebuild on its next frame: observed=%.1f theme=%.1f", otherObservedSize, other.Theme().TextStyleBody.Size)
		}
		now := renderFontSaveGeometry(t, other, fmt.Sprintf("ui-%d", size), "live-font-label")
		if now.Height <= base.Height || now.Width <= base.Width {
			t.Fatalf("single-save geometry did not grow: before=%+v after=%+v", base, now)
		}
		base = now
		fresh := gui.NewTestWindow(t, gui.WindowCfg{Width: 460, Height: 240})
		if got := fresh.Theme().TextStyleDef.Size; got != float32(size) {
			t.Fatalf("new window inherited %.1f, want %d", got, size)
		}
	}
}

func TestTerminalFontSaveAppliesOnceAndTwice(t *testing.T) {
	previousTheme, previousLanguage := gui.CurrentTheme(), i18n.Language()
	t.Cleanup(func() { gui.SetTheme(previousTheme); i18n.SetLanguage(previousLanguage) })
	i18n.SetLanguage("en")
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	ctrl, openTerminal := newFontSaveController(t, cfg)
	alreadyOpen := openTerminal("before-save")
	alreadyOpen.SetFontSize(30)
	d := &Deps{Store: &config.Store{Config: cfg}, Ctrl: ctrl}
	st := &State{Terminal: cfg.Terminal}
	win := gui.NewTestWindow(t, gui.WindowCfg{Width: 960, Height: 1000, State: st,
		OnInit: func(w *gui.Window) {
			w.SetView(func(w *gui.Window) gui.View { return panelTerminal(d, gui.State[State](w)) })
		},
	})
	for _, size := range []int{18, 22} {
		replaceSettingInput(t, win, "settings-term-font-size", strconv.Itoa(size))
		if got := st.Terminal.FontSize; got != size {
			t.Fatalf("one terminal input should set draft to %d, got %d", size, got)
		}
		clickSetting(t, win, "settings-term-save")
		waitSettingSave(t, win, st)
		if got := cfg.Terminal.FontSize; got != size {
			t.Fatalf("one terminal save persisted %d, want %d", got, size)
		}
		if got := alreadyOpen.FontSize(); got != float32(size) {
			t.Fatalf("one save left existing terminal at %.1f, want %d", got, size)
		}
		newTerm := openTerminal("after-save-" + strconv.Itoa(size))
		if got := newTerm.FontSize(); got != float32(size) {
			t.Fatalf("new terminal font %.1f, want %d", got, size)
		}
	}
}

func replaceSettingInput(t *testing.T, win *gui.Window, leaf, value string) {
	t.Helper()
	win.TestRender(nil)
	ids := win.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("resolve %s: %v", leaf, ids)
	}
	if err := win.TestKey(ids[0], gui.KeyA, gui.ModCtrl); err != nil {
		t.Fatal(err)
	}
	if err := win.TestType(ids[0], value); err != nil {
		t.Fatal(err)
	}
}

func clickSetting(t *testing.T, win *gui.Window, leaf string) {
	t.Helper()
	ids := win.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("resolve %s: %v", leaf, ids)
	}
	if err := win.TestClick(ids[0]); err != nil {
		t.Fatal(err)
	}
}

func waitSettingSave(t *testing.T, win *gui.Window, st *State) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for st.Busy && time.Now().Before(deadline) {
		runtime.Gosched()
		win.FrameFn()
	}
	if st.Busy {
		t.Fatal("settings save callback did not complete")
	}
}

func renderFontSaveGeometry(t *testing.T, win *gui.Window, name, leaf string) gui.Shape {
	t.Helper()
	dir := os.Getenv("VELA_FONT_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, name+".png")
	if err := soft.RenderToPNG(win, 2, png); err != nil {
		t.Fatal(err)
	}
	root := win.TestRender(nil)
	shape := findGeneralPanelLayout(root, leaf)
	if shape == nil || shape.Shape == nil {
		t.Fatalf("missing rendered %s", leaf)
	}
	t.Logf("%s x=%.1f y=%.1f w=%.1f h=%.1f PNG=%s", name,
		shape.Shape.X, shape.Shape.Y, shape.Shape.Width, shape.Shape.Height, png)
	return *shape.Shape
}
