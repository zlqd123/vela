package bookmarks

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/config"
	"github.com/ilaziness/vela/internal/database"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/secret"
)

func newBookmarkSaveWindow(t *testing.T) (*gui.Window, *Deps, *State, string) {
	t.Helper()
	dir := t.TempDir()
	db := database.NewDatabase(dir, zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	vault := secret.NewVault()
	d := &Deps{
		DB: db, Vault: vault,
		Store: &config.Store{Config: &config.Config{General: config.GeneralConfig{UserDataDir: dir}}},
	}
	d.Bookmarks = bookmark.New(zap.NewNop(), db, func(string) (string, error) { return vault.Get() }, nil, nil, nil, nil)
	st := &State{Editing: true, Dirty: true, Draft: bookmark.Bookmark{
		Title: "save-regression", Protocol: "ssh", Host: "example.invalid", Port: 22, User: "test-user",
		Password: "test-login-secret", GroupName: bookmark.DefaultGroupName,
	}}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 800, Height: 660, State: st})
	w.SetView(func(win *gui.Window) gui.View { return editor(win, d) })
	w.TestStep(0)
	w.TestRender(nil)
	return w, d, st, dir
}

func saveClick(t *testing.T, w *gui.Window, leaf string) {
	t.Helper()
	// Upstream fades editor bodies and dialogs in and shows transient
	// toasts; settle animations and expire any toast before clicking so
	// TestClick sees and hits the intended leaf. A toast's enter callback
	// arms its dismiss animation, so expiring one needs several steps.
	for range 4 {
		w.TestStep(4 * time.Second)
		w.TestRender(nil)
	}
	ids := w.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("%s resolves to %d targets", leaf, len(ids))
	}
	if err := w.TestClick(ids[0]); err != nil {
		t.Fatal(err)
	}
}

func saveType(t *testing.T, w *gui.Window, leaf, text string) {
	t.Helper()
	ids := w.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("%s resolves to %d targets", leaf, len(ids))
	}
	if err := w.TestType(ids[0], text); err != nil {
		t.Fatal(err)
	}
}

func waitBookmarkSave(t *testing.T, w *gui.Window, st *State) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for st.Busy {
		select {
		case <-deadline.C:
			t.Fatal("bookmark save did not finish")
		case <-tick.C:
			w.TestStep(0)
		}
	}
	w.TestRender(nil)
}

func assertNoSavedBookmarks(t *testing.T, d *Deps) {
	t.Helper()
	items, err := d.DB.BookmarkRepo.GetAllBookmarks()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unexpected persisted bookmarks: %d", len(items))
	}
}

func bookmarkSavePreview(t *testing.T, w *gui.Window, name string) {
	t.Helper()
	dir := os.Getenv("VELA_BOOKMARK_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := soft.RenderToPNG(w, 2, filepath.Join(dir, name+".png")); err != nil {
		t.Fatal(err)
	}
	root := w.TestRender(nil)
	for _, leaf := range []string{"bm-save", "vault-unlock-input", "vault-unlock-ok"} {
		for _, id := range w.ResolveID(leaf) {
			if ly, ok := root.FindByID(id); ok && ly.Shape != nil {
				s := ly.Shape
				t.Logf("%s x=%.1f y=%.1f w=%.1f h=%.1f", leaf, s.X, s.Y, s.Width, s.Height)
				if s.Width <= 0 || s.Height <= 0 || s.Y < 0 || s.Y+s.Height > 660 {
					t.Fatalf("%s is outside the editor", leaf)
				}
			}
		}
	}
}

func TestBookmarkManagerFirstSavePersistsAndReloads(t *testing.T) {
	i18n.SetLanguage("zh-CN")
	w, d, st, dir := newBookmarkSaveWindow(t)
	saveClick(t, w, "bm-save")
	if !w.DialogIsVisible() || !st.Busy {
		t.Fatal("first save must wait for vault unlock")
	}
	assertNoSavedBookmarks(t, d)
	bookmarkSavePreview(t, w, "bookmark-first-unlock")
	saveType(t, w, "vault-unlock-input", "test-master-password")
	saveClick(t, w, "vault-unlock-ok")
	waitBookmarkSave(t, w, st)
	if st.Draft.ID == "" || st.Dirty {
		t.Fatal("save did not complete in the editor")
	}
	id := st.Draft.ID
	stored, err := d.DB.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := stored.Password
	if ciphertext == "" || ciphertext == "test-login-secret" || ciphertext == bookmark.PasswordMask {
		t.Fatal("password was not encrypted at rest")
	}
	st.Draft.Title = "saved-edited-title"
	st.Dirty = true
	saveClick(t, w, "bm-save")
	waitBookmarkSave(t, w, st)
	if st.Draft.ID != id || st.Dirty {
		t.Fatalf("update did not keep the persisted bookmark identity: id=%q have=%q dirty=%v busy=%v title=%q editing=%v dialog=%v", id, st.Draft.ID, st.Dirty, st.Busy, st.Draft.Title, st.Editing, w.DialogIsVisible())
	}
	bookmarkSavePreview(t, w, "bookmark-saved-editor")
	if err := d.DB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := database.NewDatabase(dir, zap.NewNop())
	if err := reopened.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc := bookmark.New(zap.NewNop(), reopened, func(string) (string, error) { return "test-master-password", nil }, nil, nil, nil, nil)
	got, err := svc.GetDecrypted(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "saved-edited-title" || got.Password != "test-login-secret" || got.Host != "example.invalid" {
		t.Fatal("reloaded bookmark did not preserve saved data")
	}
	row, err := reopened.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Password != ciphertext {
		t.Fatal("untouched masked password was rewritten on update")
	}
}

func TestBookmarkManagerCancelAndWrongVaultPasswordDoNotSave(t *testing.T) {
	w, d, st, _ := newBookmarkSaveWindow(t)
	if err := secret.SaveVerifier(d.Store.UserDataDir(), "test-master-password"); err != nil {
		t.Fatal(err)
	}
	saveClick(t, w, "bm-save")
	saveClick(t, w, "vault-unlock-cancel")
	if st.Busy || !st.Dirty {
		t.Fatal("cancel must release busy and preserve the draft")
	}
	assertNoSavedBookmarks(t, d)
	saveClick(t, w, "bm-save")
	saveType(t, w, "vault-unlock-input", "wrong-test-password")
	saveClick(t, w, "vault-unlock-ok")
	if !w.DialogIsVisible() {
		t.Fatal("wrong password must keep the unlock dialog open")
	}
	if _, err := d.Vault.Get(); err == nil {
		t.Fatal("wrong password unlocked vault")
	}
	assertNoSavedBookmarks(t, d)
	saveClick(t, w, "vault-unlock-cancel")
}
