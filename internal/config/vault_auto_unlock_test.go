package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestVaultAutoUnlockPreferenceDefaultsOffAndRoundTrips(t *testing.T) {
	cfg := Default()
	if cfg.General.VaultAutoUnlock {
		t.Fatal("automatic unlock must require explicit opt-in")
	}
	if err := toml.Unmarshal([]byte("[general]\ntheme = 'dark'\n"), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.General.VaultAutoUnlock {
		t.Fatal("old config must remain manual")
	}
	for _, enabled := range []bool{true, false} {
		cfg.General.VaultAutoUnlock = enabled
		path := filepath.Join(t.TempDir(), FileName)
		store := &Store{Config: cfg, userConfigFile: path}
		if err := store.Save(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		reloaded := Default()
		if err := toml.Unmarshal(data, reloaded); err != nil {
			t.Fatal(err)
		}
		if reloaded.General.VaultAutoUnlock != enabled {
			t.Fatalf("saved preference = %t, want %t", reloaded.General.VaultAutoUnlock, enabled)
		}
	}
}
