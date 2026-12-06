package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/secret"
	"github.com/ilaziness/vela/ui/fonts"
)

func TestVaultAutoUnlockPlatformHintVisibility(t *testing.T) {
	previous := i18n.Language()
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	for _, language := range []string{"en", "zh-CN", "zh-TW"} {
		t.Run(language, func(t *testing.T) {
			i18n.SetLanguage(language)
			st := &State{General: config.Default().General}
			w := gui.NewTestWindow(t, gui.WindowCfg{Width: 620, Height: 180, State: st, OnInit: func(w *gui.Window) {
				w.SetView(func(*gui.Window) gui.View { return vaultAutoUnlockOption(st) })
			}})
			root := w.TestRender(nil)
			if findGeneralPanelLayout(root, "settings-vault-auto-unlock") == nil {
				t.Fatal("automatic unlock switch must remain visible")
			}
			hint := findGeneralPanelLayout(root, "settings-vault-auto-unlock-hint")
			if secret.AutoUnlockSupported() && hint != nil {
				t.Fatal("removed explanation must not be rendered")
			}
			if !secret.AutoUnlockSupported() && hint == nil {
				t.Fatal("unsupported-platform explanation must remain visible")
			}
		})
	}
}

func TestVaultAutoUnlockRealSettingsViewport(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	previousTheme, previousLanguage := gui.CurrentTheme(), i18n.Language()
	t.Cleanup(func() { gui.SetTheme(previousTheme); i18n.SetLanguage(previousLanguage) })
	for _, size := range []int{14, 22, 32} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			cfg := config.Default()
			cfg.General.UserDataDir = t.TempDir()
			cfg.General.FontSize = size
			cfg.General.Language = "zh-CN"
			i18n.SetLanguage("zh-CN")
			fonts.Apply(cfg)
			vault := secret.NewVault()
			vault.Set("viewport-only-master-password")
			d := &Deps{Store: &config.Store{Config: cfg}, Vault: vault}
			st := &State{General: cfg.General, ActiveNav: navGeneral, loaded: true}
			w := gui.NewTestWindow(t, gui.WindowCfg{Width: 960, Height: 720, State: st, OnInit: func(w *gui.Window) {
				w.SetView(func(w *gui.Window) gui.View { return Root(w, d) })
			}})
			dir := os.Getenv("VELA_VAULT_PREVIEW_DIR")
			if dir == "" {
				dir = t.TempDir()
			}
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			before := filepath.Join(dir, fmt.Sprintf("vault-settings-960x720-font%d-top.png", size))
			if err := soft.RenderToPNG(w, 2, before); err != nil {
				t.Fatal(err)
			}
			root := w.TestRender(nil)
			save := findGeneralPanelLayout(root, "settings-general-save")
			if save == nil || save.Shape == nil {
				t.Fatal("save action absent")
			}
			t.Logf("font=%d initial save y=%.1f h=%.1f viewport=960x720 PNG=%s", size, save.Shape.Y, save.Shape.Height, before)
			if save.Shape.Y+save.Shape.Height > 720 {
				ids := w.ResolveID("settings-general-scroll")
				if len(ids) != 1 {
					t.Fatalf("scroll viewport not addressable: %v", ids)
				}
				if err := w.TestScroll(ids[0], 0, -5000); err != nil {
					t.Fatalf("scroll to reachable save: %v", err)
				}
			}
			png := filepath.Join(dir, fmt.Sprintf("vault-settings-960x720-font%d-controls.png", size))
			if err := soft.RenderToPNG(w, 2, png); err != nil {
				t.Fatal(err)
			}
			root = w.TestRender(nil)
			if findGeneralPanelLayout(root, "settings-vault-auto-unlock-hint") != nil {
				t.Fatal("Windows automatic unlock must not render the removed explanation")
			}
			var end float32
			for _, id := range []string{"settings-vault-auto-unlock", "settings-general-save"} {
				ly := findGeneralPanelLayout(root, id)
				if ly == nil || ly.Shape == nil {
					t.Fatalf("missing %s", id)
				}
				s := ly.Shape
				t.Logf("font=%d reachable %s x=%.1f y=%.1f w=%.1f h=%.1f PNG=%s", size, id, s.X, s.Y, s.Width, s.Height, png)
				if s.Width <= 0 || s.Height <= 0 || s.Y < end || s.Y+s.Height > 720 || s.X < 0 || s.X+s.Width > 960 {
					t.Fatalf("control clipped or overlapping: %s %+v", id, s)
				}
				end = s.Y + s.Height
			}
			clickSetting(t, w, "settings-vault-auto-unlock")
			if !st.General.VaultAutoUnlock {
				t.Fatal("visible switch was not clickable")
			}
			clickSetting(t, w, "settings-general-save")
			waitSettingSave(t, w, st)
			if !cfg.General.VaultAutoUnlock {
				t.Fatal("reachable save action did not persist")
			}
		})
	}
}
