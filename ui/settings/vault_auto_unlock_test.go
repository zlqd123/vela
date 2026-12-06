package settings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/secret"
)

func TestVaultAutoUnlockGeneralPanelEnableDisableAndGeometry(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	applog.SetDefault(zap.NewNop())
	previous := i18n.Language()
	i18n.SetLanguage("zh-CN")
	t.Cleanup(func() { i18n.SetLanguage(previous) })
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	cfg.General.Language = "zh-CN"
	vault := secret.NewVault()
	vault.Set("temporary-master-password")
	if err := secret.SaveVerifier(cfg.General.UserDataDir, "temporary-master-password"); err != nil {
		t.Fatal(err)
	}
	d := &Deps{Store: &config.Store{Config: cfg}, Vault: vault}
	st := &State{General: cfg.General}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 620, Height: 1000, State: st, OnInit: func(w *gui.Window) {
		w.SetView(func(*gui.Window) gui.View { return panelGeneral(d, st) })
	}})
	dir := os.Getenv("VELA_VAULT_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		name := "vault-auto-unlock-off.png"
		if enabled {
			name = "vault-auto-unlock-on.png"
		}
		png := filepath.Join(dir, name)
		if err := soft.RenderToPNG(w, 2, png); err != nil {
			t.Fatal(err)
		}
		root := w.TestRender(nil)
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
			t.Logf("enabled=%v %s x=%.1f y=%.1f w=%.1f h=%.1f PNG=%s", enabled, id, s.X, s.Y, s.Width, s.Height, png)
			if s.Width <= 0 || s.Height <= 0 || s.Y < end || s.Y+s.Height > 1000 {
				t.Fatalf("invalid/overlapping/clipped %s: %+v", id, s)
			}
			end = s.Y + s.Height
		}
		if st.General.VaultAutoUnlock != enabled {
			t.Fatal("unexpected draft preference")
		}
		if !enabled {
			clickSetting(t, w, "settings-vault-auto-unlock")
			clickSetting(t, w, "settings-general-save")
			waitSettingSave(t, w, st)
			if !cfg.General.VaultAutoUnlock {
				t.Fatal("enabled option not saved")
			}
			if _, err := os.Stat(secret.AutoUnlockPath(cfg.General.UserDataDir)); err != nil {
				t.Fatal(err)
			}
			vault.Clear()
			if ok, err := secret.TryAutoUnlock(vault, cfg.General.UserDataDir, nil); !ok || err != nil {
				t.Fatalf("saved auto credential = %v, %v", ok, err)
			}
		}
	}
	clickSetting(t, w, "settings-vault-auto-unlock")
	clickSetting(t, w, "settings-general-save")
	waitSettingSave(t, w, st)
	if cfg.General.VaultAutoUnlock {
		t.Fatal("disabled option not saved")
	}
	if _, err := os.Stat(secret.AutoUnlockPath(cfg.General.UserDataDir)); !os.IsNotExist(err) {
		t.Fatalf("disable left credential: %v", err)
	}
	if _, err := os.Stat(secret.VerifierPath(cfg.General.UserDataDir)); err != nil {
		t.Fatal("disable removed verifier")
	}
}

func TestVaultAutoUnlockEnableLockedUsesExistingPromptAndCancelDoesNotPersist(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	cfg.General.Language = "zh-CN"
	vault := secret.NewVault()
	d := &Deps{Store: &config.Store{Config: cfg}, Vault: vault}
	st := &State{General: cfg.General}
	st.General.VaultAutoUnlock = true
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 620, Height: 1000, State: st})
	saveGeneral(w, d)
	if !w.DialogIsVisible() {
		t.Fatal("locked vault must verify once")
	}
	if cfg.General.VaultAutoUnlock {
		t.Fatal("unverified option persisted")
	}
	if _, err := os.Stat(secret.AutoUnlockPath(cfg.General.UserDataDir)); !os.IsNotExist(err) {
		t.Fatal("credential saved before verification")
	}
	w.DialogDismiss()
	if cfg.General.VaultAutoUnlock {
		t.Fatal("cancelled enabling changed saved preference")
	}
}

func TestVaultAutoUnlockRejectsChangedCiphertextDespiteMatchingVerifier(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	applog.SetDefault(zap.NewNop())
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	if err := secret.SaveVerifier(cfg.General.UserDataDir, "previous-password"); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := secret.Encrypt("imported-password", "temporary-api-key")
	if err != nil {
		t.Fatal(err)
	}
	cfg.AI.APIKeyEncrypted = ciphertext
	vault := secret.NewVault()
	vault.Set("previous-password")
	d := &Deps{Store: &config.Store{Config: cfg}, Vault: vault}
	draft := cfg.General
	draft.VaultAutoUnlock = true
	if err := persistGeneral(d, draft); err == nil {
		t.Fatal("cached process password was trusted after ciphertext changed")
	}
	if cfg.General.VaultAutoUnlock || cfg.AI.APIKeyEncrypted != ciphertext {
		t.Fatal("failed enabling changed preference or user ciphertext")
	}
	if _, err := os.Stat(secret.AutoUnlockPath(cfg.General.UserDataDir)); !os.IsNotExist(err) {
		t.Fatal("stale process password was persisted")
	}
}

func TestVaultAutoUnlockRejectsWrongAlreadyUnlockedPassword(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	applog.SetDefault(zap.NewNop())
	cfg := config.Default()
	cfg.General.UserDataDir = t.TempDir()
	if err := secret.SaveVerifier(cfg.General.UserDataDir, "correct"); err != nil {
		t.Fatal(err)
	}
	vault := secret.NewVault()
	vault.Set("wrong")
	d := &Deps{Store: &config.Store{Config: cfg}, Vault: vault}
	draft := cfg.General
	draft.VaultAutoUnlock = true
	if err := persistGeneral(d, draft); err == nil {
		t.Fatal("unverified in-memory password accepted")
	}
	if cfg.General.VaultAutoUnlock {
		t.Fatal("invalid option persisted")
	}
	if _, err := vault.Get(); err == nil {
		t.Fatal("incorrect vault password was not cleared")
	}
	if _, err := os.Stat(secret.AutoUnlockPath(cfg.General.UserDataDir)); !os.IsNotExist(err) {
		t.Fatal("incorrect password cached")
	}
}
