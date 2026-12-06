package vaultprompt

import (
	"os"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/secret"
)

func TestAutomaticUnlockUsesSameGateWithoutDialog(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	dir := t.TempDir()
	if err := secret.SaveVerifier(dir, "temporary-password"); err != nil {
		t.Fatal(err)
	}
	if err := secret.SaveAutoUnlock(dir, "temporary-password"); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		vault := secret.NewVault()
		w := newAutoUnlockWindow(t)
		ran := false
		Unlock(w, UnlockCfg{Vault: vault, UserDataDir: dir, AutoUnlock: enabled, Probe: func(pw string) bool { return pw == "temporary-password" }, OnUnlocked: func(*gui.Window) { ran = true }})
		if ran != enabled || w.DialogIsVisible() == enabled {
			t.Fatalf("enabled=%v ran=%v dialog=%v", enabled, ran, w.DialogIsVisible())
		}
		if !enabled {
			w.DialogDismiss()
		}
	}
}

func TestCorruptAutomaticCredentialFallsBackAndManualUnlockRepairs(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	applog.SetDefault(zap.NewNop())
	dir := t.TempDir()
	if err := secret.SaveVerifier(dir, "correct"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret.AutoUnlockPath(dir), []byte("not a dpapi credential"), 0600); err != nil {
		t.Fatal(err)
	}
	vault := secret.NewVault()
	w := newAutoUnlockWindow(t)
	ran := false
	Unlock(w, UnlockCfg{Vault: vault, UserDataDir: dir, AutoUnlock: true, OnUnlocked: func(*gui.Window) { ran = true }})
	if !w.DialogIsVisible() || ran {
		t.Fatal("bad cache must use existing manual prompt")
	}
	w.TestRender(nil)
	ids := w.ResolveID(inputLeafID)
	if len(ids) != 1 {
		t.Fatalf("password input missing: %v", ids)
	}
	if err := w.TestType(ids[0], "wrong"); err != nil {
		t.Fatal(err)
	}
	if err := w.TestKey(ids[0], gui.KeyEnter, 0); err != nil {
		t.Fatal(err)
	}
	if !w.DialogIsVisible() || ran {
		t.Fatal("wrong password bypassed manual verification")
	}
	if err := w.TestKey(ids[0], gui.KeyA, gui.ModCtrl); err != nil {
		t.Fatal(err)
	}
	if err := w.TestType(ids[0], "correct"); err != nil {
		t.Fatal(err)
	}
	if err := w.TestKey(ids[0], gui.KeyEnter, 0); err != nil {
		t.Fatal(err)
	}
	if w.DialogIsVisible() || !ran {
		t.Fatal("verified manual unlock did not resume gate")
	}
	vault.Clear()
	if ok, err := secret.TryAutoUnlock(vault, dir, nil); !ok || err != nil {
		t.Fatalf("manual unlock did not repair automatic credential: %v %v", ok, err)
	}
}

func newAutoUnlockWindow(t *testing.T) *gui.Window {
	t.Helper()
	return gui.NewTestWindow(t, gui.WindowCfg{Width: 640, Height: 480, OnInit: func(w *gui.Window) {
		w.SetView(func(*gui.Window) gui.View {
			return gui.Text(gui.TextCfg{Text: "Vault gate regression", Sizing: gui.FillFit})
		})
	}})
}
