package settings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"
	"github.com/pelletier/go-toml/v2"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
)

func TestGeneralPanelUpdateCheckSwitchVisibleAndDefaultOn(t *testing.T) {
	previousLanguage := i18n.Language()
	i18n.SetLanguage("zh-CN")
	defer i18n.SetLanguage(previousLanguage)

	st := &State{General: config.Default().General}
	if !st.General.DisableAutoCheckUpdate {
		t.Fatal("new general settings should default to disabling automatic checks")
	}
	if got := i18n.T("settings.general.disable_auto_check_update"); got != "禁止自动检查更新" {
		t.Fatalf("Chinese switch label = %q", got)
	}

	win := gui.NewTestWindow(t, gui.WindowCfg{
		Width:  460,
		Height: 620,
		State:  st,
		OnInit: func(w *gui.Window) {
			w.SetView(func(*gui.Window) gui.View { return panelGeneral(&Deps{}, st) })
		},
	})
	png := os.Getenv("VELA_SETTINGS_PREVIEW")
	if png == "" {
		png = filepath.Join(t.TempDir(), "settings-general.png")
	} else if err := os.MkdirAll(filepath.Dir(png), 0755); err != nil {
		t.Fatal(err)
	}
	if err := soft.RenderToPNG(win, 2, png); err != nil {
		t.Fatal(err)
	}

	root := win.TestRender(nil)
	layout := findGeneralPanelLayout(root, "settings-disable-auto-check-update")
	if layout == nil || layout.Shape == nil {
		t.Fatal("disable-update-check switch was not rendered")
	}
	t.Logf("disable-update-check switch x=%.1f y=%.1f w=%.1f h=%.1f; PNG=%s",
		layout.Shape.X, layout.Shape.Y, layout.Shape.Width, layout.Shape.Height, png)
	if layout.Shape.Width <= 0 || layout.Shape.Height <= 0 {
		t.Fatalf("switch has invalid geometry: %+v", layout.Shape)
	}

	ids := win.ResolveID("settings-disable-auto-check-update")
	if len(ids) == 0 {
		t.Fatal("switch has no effective ID")
	}
	if err := win.TestClick(ids[0]); err != nil {
		t.Fatalf("click disable-update-check switch: %v", err)
	}
	if st.General.DisableAutoCheckUpdate {
		t.Fatal("clicking the enabled disable switch should allow automatic checks")
	}

	// SaveGeneral mirrors the legacy field before writing; verify the persisted
	// configuration reloads the enabled state rather than reverting to default.
	st.General.AutoCheckUpdate = !st.General.DisableAutoCheckUpdate
	data, err := toml.Marshal(st.General)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := config.Default().General
	if err := toml.Unmarshal(data, &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.DisableAutoCheckUpdate || !reloaded.AutoCheckUpdate {
		t.Fatalf("reloaded preference = disable:%t auto:%t", reloaded.DisableAutoCheckUpdate, reloaded.AutoCheckUpdate)
	}
}

func findGeneralPanelLayout(layout *gui.Layout, id string) *gui.Layout {
	if layout == nil || layout.Shape == nil {
		return nil
	}
	if layout.Shape.ID == id {
		return layout
	}
	for i := range layout.Children {
		if found := findGeneralPanelLayout(&layout.Children[i], id); found != nil {
			return found
		}
	}
	return nil
}
