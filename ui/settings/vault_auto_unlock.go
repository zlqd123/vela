package settings

import (
	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/secret"
	"github.com/ilaziness/vela/internal/usererr"
	"github.com/ilaziness/vela/internal/vaultcheck"
	"github.com/ilaziness/vela/ui/layout"
)

func vaultAutoUnlockOption(st *State) gui.View {
	content := []gui.View{
		gui.Switch(gui.SwitchCfg{
			ID: "settings-vault-auto-unlock", Label: i18n.T("settings.general.vault_auto_unlock"),
			Selected: st.General.VaultAutoUnlock, Disabled: !secret.AutoUnlockSupported(),
			OnClick: func(ctx gui.EventCtx) { ctx.Consume(); st.General.VaultAutoUnlock = !st.General.VaultAutoUnlock },
		}),
	}
	if !secret.AutoUnlockSupported() {
		content = append(content, gui.Text(gui.TextCfg{ID: "settings-vault-auto-unlock-hint", Text: i18n.T("settings.general.vault_auto_unlock_unavailable"), TextStyle: gui.CurrentTheme().TextStyleSecondary, Mode: gui.TextModeWrap, Sizing: gui.FillFit}))
	}
	return gui.Column(layout.Flush(gui.ContainerCfg{
		Sizing: gui.FillFit, Spacing: gui.SpacingTight,
		Content: content,
	}))
}

func autoUnlockUnavailable() error {
	return usererr.Coded("settings.general.vault_auto_unlock_unavailable", "Automatic vault unlock is only available on Windows")
}
func autoUnlockDirectoryChange() error {
	return usererr.Coded("settings.general.vault_auto_unlock_change_dir", "Save the new data directory and restart before enabling automatic vault unlock")
}

// Runs on the existing settings-save worker, not during view construction.
// A cached process password is not sufficient proof: validate against both the
// verifier and current ciphertexts before saving a DPAPI credential.
func prepareVaultAutoUnlock(d *Deps, draft config.GeneralConfig) (err error) {
	defer func() {
		if err != nil {
			applog.L().Warn("update automatic vault unlock setting", zap.Error(err))
		}
	}()
	dir := d.Store.UserDataDir()
	if !draft.VaultAutoUnlock {
		return secret.ClearAutoUnlock(dir)
	}
	if !secret.AutoUnlockSupported() {
		return autoUnlockUnavailable()
	}
	if draft.UserDataDir != dir {
		return autoUnlockDirectoryChange()
	}
	if d.Vault == nil {
		return secret.ErrPasswordNotSet
	}
	password, err := d.Vault.Get()
	if err != nil {
		return err
	}
	verifier, err := secret.LoadVerifierCiphertext(dir)
	if err != nil {
		return err
	}
	if verifier != "" && secret.CheckPassword(verifier, password) != nil {
		d.Vault.Clear()
		return usererr.Coded("error.password_invalid", "Invalid password")
	}
	if vaultcheck.HasEncryptedSecrets(d.Store, d.DB) && !vaultcheck.ProbePassword(d.Store, d.DB, password) {
		d.Vault.Clear()
		return usererr.Coded("error.password_invalid", "Invalid password")
	}
	if err := secret.EnsureVerifier(dir, password); err != nil {
		return err
	}
	return secret.SaveAutoUnlock(dir, password)
}
