package app

import (
	"os"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/secret"
)

func TestSharedVaultGateAutoUnlockResumesQueuedJob(t *testing.T) {
	if !secret.AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	applog.SetDefault(zap.NewNop())
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "corrupt"}[corrupt], func(t *testing.T) {
			dir := t.TempDir()
			if err := secret.SaveVerifier(dir, "gate-password"); err != nil {
				t.Fatal(err)
			}
			if err := secret.SaveAutoUnlock(dir, "gate-password"); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				if err := os.WriteFile(secret.AutoUnlockPath(dir), []byte("broken cache"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := &config.Store{Config: &config.Config{General: config.GeneralConfig{UserDataDir: dir, VaultAutoUnlock: true}}}
			vault := secret.NewVault()
			w := newTestWindow(t, &State{})
			c := NewController(nil, nil, zap.NewNop())
			c.SetWindow(w)
			c.SetBookmarkDial(BookmarkDialDeps{Vault: vault, Store: store})
			ran, aborted := false, false
			c.withVault(w, "shared AI/bookmark vault gate", func(*gui.Window) { ran = true }, func(*gui.Window) { aborted = true })
			if ran == corrupt || w.DialogIsVisible() != corrupt {
				t.Fatalf("corrupt=%t ran=%t dialog=%t", corrupt, ran, w.DialogIsVisible())
			}
			if corrupt {
				w.DialogDismiss()
				c.cancelVaultUnlock(w)
			}
			if aborted != corrupt || len(c.vaultJobs) != 0 || c.vaultUnlocking {
				t.Fatal("shared gate did not finish/cancel its queue")
			}
		})
	}
}
