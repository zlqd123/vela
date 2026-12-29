package config

import (
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestGeneralConfigNormalize(t *testing.T) {
	cfg := GeneralConfig{Font: "  Fira Code; } body { color: red  ", FontSize: 0}
	cfg.Normalize()
	if cfg.Font != "Fira Code  body  color: red" {
		t.Fatalf("font = %q", cfg.Font)
	}
	if cfg.FontSize != 14 {
		t.Fatalf("font size = %d", cfg.FontSize)
	}

	cfg = GeneralConfig{Font: "\"Segoe UI\"", FontSize: 80}
	cfg.Normalize()
	if cfg.Font != "Segoe UI" {
		t.Fatalf("font = %q", cfg.Font)
	}
	if cfg.FontSize != 14 {
		t.Fatalf("font size = %d", cfg.FontSize)
	}

	cfg = GeneralConfig{Font: "  ", FontSize: 16}
	cfg.Normalize()
	if cfg.Font != "" || cfg.FontSize != 16 {
		t.Fatalf("cfg = %+v", cfg)
	}

	cfg = GeneralConfig{}
	cfg.Normalize()
	if cfg.Theme != defaultGeneralTheme {
		t.Fatalf("empty theme = %q", cfg.Theme)
	}

	cfg = GeneralConfig{Theme: "  Light  "}
	cfg.Normalize()
	if cfg.Theme != "Light" {
		t.Fatalf("theme = %q", cfg.Theme)
	}

	if Default().General.Theme != defaultGeneralTheme {
		t.Fatalf("default theme = %q", Default().General.Theme)
	}
}

func TestGeneralConfigUpdateCheckDefaultsAndLegacyConfig(t *testing.T) {
	defaults := Default().General
	if defaults.AutoCheckUpdate {
		t.Fatal("default auto_check_update should be false")
	}
	if !defaults.DisableAutoCheckUpdate {
		t.Fatal("default disable_auto_check_update should be true")
	}

	legacy := []byte("[general]\nauto_check_update = true\n")
	t.Run("old app config", func(t *testing.T) {
		cfg := AppConfig{General: Default().General}
		if err := toml.Unmarshal(legacy, &cfg); err != nil {
			t.Fatal(err)
		}
		if !cfg.General.AutoCheckUpdate || !cfg.General.DisableAutoCheckUpdate {
			t.Fatalf("legacy app general = %+v; old true must not enable startup checks", cfg.General)
		}
	})
	t.Run("old user config", func(t *testing.T) {
		cfg := Default()
		if err := toml.Unmarshal(legacy, cfg); err != nil {
			t.Fatal(err)
		}
		if !cfg.General.AutoCheckUpdate || !cfg.General.DisableAutoCheckUpdate {
			t.Fatalf("legacy user general = %+v; old true must not enable startup checks", cfg.General)
		}
	})
}

func TestGeneralConfigExplicitUpdateCheckPreferenceRoundTrips(t *testing.T) {
	cfg := Default()
	cfg.General.DisableAutoCheckUpdate = false
	cfg.General.AutoCheckUpdate = !cfg.General.DisableAutoCheckUpdate
	data, err := toml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	reloaded := Default()
	if err := toml.Unmarshal(data, reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.General.DisableAutoCheckUpdate {
		t.Fatal("explicitly enabling automatic checks should persist disable=false")
	}
	if !reloaded.General.AutoCheckUpdate {
		t.Fatal("compatibility field should mirror the enabled preference")
	}
}

func TestIdleLockTimeoutOK(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want bool
	}{
		{0, false},
		{1, true},
		{15, true},
		{60, true},
		{61, false},
		{-1, false},
	} {
		if got := IdleLockTimeoutOK(tc.n); got != tc.want {
			t.Fatalf("IdleLockTimeoutOK(%d) = %v, want %v", tc.n, got, tc.want)
		}
	}
	cfg := GeneralConfig{IdleLock: true, IdleLockMinutes: 99}
	cfg.Normalize()
	if cfg.IdleLockMinutes != 99 {
		t.Fatalf("Normalize must leave idle_lock_minutes alone, got %d", cfg.IdleLockMinutes)
	}
}
