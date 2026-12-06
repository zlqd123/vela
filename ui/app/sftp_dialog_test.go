package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ilaziness/vela/internal/config"
)

func TestNativeDialogStartDirPrefersRememberedValidDirectory(t *testing.T) {
	root := t.TempDir()
	rememberedDir := filepath.Join(root, "remembered")
	paneDir := filepath.Join(root, "pane")
	for _, dir := range []string{rememberedDir, paneDir} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{General: config.GeneralConfig{UserDataDir: root}}
	if err := (&config.Store{Config: cfg}).SetLastDialogDir(rememberedDir); err != nil {
		t.Fatal(err)
	}
	store := &config.Store{Config: cfg}
	store.LoadLocalState()
	ctrl := &Controller{store: store}

	if got := ctrl.nativeDialogStartDir(paneDir); got != rememberedDir {
		t.Fatalf("native dialog start dir = %q, want remembered dir %q", got, rememberedDir)
	}

	if err := os.RemoveAll(rememberedDir); err != nil {
		t.Fatal(err)
	}
	if got := ctrl.nativeDialogStartDir(paneDir); got != paneDir {
		t.Fatalf("native dialog start dir with stale remembered dir = %q, want pane dir %q", got, paneDir)
	}
}
