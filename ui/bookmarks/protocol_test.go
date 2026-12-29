package bookmarks

import (
	"testing"
	"time"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/database"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/secret"
)

func clickBookmarkSegment(t *testing.T, w *gui.Window, leaf string, index int) {
	t.Helper()
	ids := w.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("%s resolves to %d targets", leaf, len(ids))
	}
	w.TestStep(400 * time.Millisecond)
	target := gui.ScopeIDN(ids[0], "opt", index)
	if leaf == "bm-tabs" {
		// Upstream replaced the category Segment with a TabBar keyed by tab ID.
		tabs := []string{tabBasic, tabConnection, tabAuth, tabSession}
		if index < 0 || index >= len(tabs) {
			t.Fatalf("tab index %d out of range", index)
		}
		target = gui.ScopeID(ids[0], "tab", tabs[index])
	}
	if err := w.TestClick(target); err != nil {
		t.Fatal(err)
	}
	w.TestStep(400 * time.Millisecond)
	w.TestRender(nil)
}

func TestSFTPBookmarkSelectorSaveAndReopen(t *testing.T) {
	i18n.SetLanguage("zh-CN")
	w, d, st, dir := newBookmarkSaveWindow(t)
	st.ActiveTab = tabConnection
	st.Draft.PrivateKey = "/keys/id_ed25519"
	st.Draft.PrivateKeyPassword = "key-secret"
	st.Draft.ProxyPassword = "proxy-secret"
	st.Draft.ProxyJumpID = "ssh-jump"
	st.Draft.StartupCmd = "old terminal command"
	st.Draft.Term = "xterm"
	st.EnvText = "old invalid terminal environment"
	w.TestRender(nil)
	clickBookmarkSegment(t, w, "bm-proto", 1)
	if st.Draft.Protocol != "sftp" || st.Draft.Host != "example.invalid" || st.Draft.Password != "test-login-secret" || st.Draft.ProxyJumpID != "ssh-jump" {
		t.Fatal("selecting SFTP lost shared SSH connection fields")
	}
	if st.EnvText != "" || st.Draft.StartupCmd != "" || st.Draft.Term != "" {
		t.Fatal("selecting SFTP retained terminal options")
	}
	saveClick(t, w, "bm-save")
	if !w.DialogIsVisible() {
		t.Fatal("SFTP save did not require vault unlock")
	}
	assertNoSavedBookmarks(t, d)
	bookmarkSavePreview(t, w, "bookmark-sftp-vault-unlock")
	saveType(t, w, "vault-unlock-input", "sftp-master")
	saveClick(t, w, "vault-unlock-ok")
	waitBookmarkSave(t, w, st)
	if st.Draft.ID == "" || st.Dirty || st.Draft.Protocol != "sftp" || !st.HasPassword || !st.HasKeyPassword || !st.HasProxyPass {
		t.Fatal("SFTP save did not reload its masked editable draft")
	}
	id := st.Draft.ID
	stored, err := d.DB.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Protocol != "sftp" || stored.Password == "test-login-secret" || stored.PrivateKeyPassword == "key-secret" || stored.ProxyPassword == "proxy-secret" {
		t.Fatal("SFTP secrets were not encrypted at rest")
	}
	st.ActiveTab = tabConnection
	w.TestRender(nil)
	clickBookmarkSegment(t, w, "bm-proto", 0)
	clickBookmarkSegment(t, w, "bm-proto", 1)
	if !st.HasPassword || !st.HasKeyPassword || !st.HasProxyPass || st.Draft.Password != bookmark.PasswordMask {
		t.Fatal("SSH/SFTP switch lost stored credential masks")
	}
	st.Draft.Title = "edited-sftp"
	saveClick(t, w, "bm-save")
	waitBookmarkSave(t, w, st)
	updated, err := d.DB.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Password != stored.Password || updated.PrivateKeyPassword != stored.PrivateKeyPassword || updated.ProxyPassword != stored.ProxyPassword {
		t.Fatal("SFTP edit replaced untouched masked credentials")
	}
	if err := d.DB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := database.NewDatabase(dir, zap.NewNop())
	if err := reopened.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc := bookmark.New(zap.NewNop(), reopened, func(string) (string, error) { return "sftp-master", nil }, nil, nil, nil, nil)
	got, err := svc.GetDecrypted(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "sftp" || got.Title != "edited-sftp" || got.Password != "test-login-secret" || got.PrivateKeyPassword != "key-secret" || got.ProxyPassword != "proxy-secret" || got.ProxyJumpID != "ssh-jump" {
		t.Fatalf("SFTP bookmark did not survive database reopen: proto=%q title=%q pwOK=%v keyOK=%v proxyPWOK=%v jump=%q (want jump=%q)", got.Protocol, got.Title, got.Password == "test-login-secret", got.PrivateKeyPassword == "key-secret", got.ProxyPassword == "proxy-secret", got.ProxyJumpID, "ssh-jump")
	}
}

func TestSFTPBookmarkVaultCancelAndWrongPasswordDoNotSave(t *testing.T) {
	w, d, st, _ := newBookmarkSaveWindow(t)
	st.Draft.Protocol = "sftp"
	if err := secret.SaveVerifier(d.Store.UserDataDir(), "sftp-master"); err != nil {
		t.Fatal(err)
	}
	saveClick(t, w, "bm-save")
	saveClick(t, w, "vault-unlock-cancel")
	if st.Busy || !st.Dirty || st.Draft.Protocol != "sftp" {
		t.Fatal("cancel did not preserve SFTP draft")
	}
	assertNoSavedBookmarks(t, d)
	saveClick(t, w, "bm-save")
	saveType(t, w, "vault-unlock-input", "wrong-password")
	saveClick(t, w, "vault-unlock-ok")
	if !w.DialogIsVisible() {
		t.Fatal("wrong password closed SFTP vault prompt")
	}
	if _, err := d.Vault.Get(); err == nil {
		t.Fatal("wrong password unlocked the vault")
	}
	assertNoSavedBookmarks(t, d)
	saveClick(t, w, "vault-unlock-cancel")
}

func TestSFTPBookmarkDraftValidatesProxyAndIgnoresTerminalSettings(t *testing.T) {
	st := &State{Draft: bookmark.Bookmark{Title: "files", Protocol: "sftp", ProxyMode: "custom"}, EnvText: "invalid terminal env"}
	if _, err := prepareDraftForSave(st); err == nil {
		t.Fatal("SFTP draft accepted invalid custom proxy")
	}
	st.Draft.ProxyMode = "none"
	st.Draft.StartupCmd = "invalid" + string(rune(10)) + "terminal command"
	st.Draft.Term = "xterm"
	st.Draft.Charset = "invalid"
	b, err := prepareDraftForSave(st)
	if err != nil || b.Protocol != "sftp" || b.EnvVars != "" || b.StartupCmd != "" || b.Term != "" || b.Charset != "" {
		t.Fatalf("SFTP draft did not ignore terminal settings: %v", err)
	}
}

func TestSFTPBookmarkJumpCandidatesOnlyIncludeSSH(t *testing.T) {
	st := &State{Draft: bookmark.Bookmark{ID: "self", Protocol: "sftp"}, Groups: []*bookmark.Group{{Bookmarks: []bookmark.Bookmark{
		{ID: "self", Protocol: "ssh"}, {ID: "ssh-jump", Protocol: "ssh", Title: "SSH jump"},
		{ID: "sftp-target", Protocol: "sftp"}, {ID: "serial-port", Protocol: "serial"},
	}}}}
	opts := jumpSelectOptions(st)
	if len(opts) != 2 || opts[0].Value != "" || opts[1].Value != "ssh-jump" {
		t.Fatal("SFTP target jump candidates included a non-SSH or self bookmark")
	}
}

type bookmarkRect struct{ x, y, w, h float32 }

func bookmarkGeometry(t *testing.T, w *gui.Window, leaf string, width, height float32) bookmarkRect {
	t.Helper()
	ids := w.ResolveID(leaf)
	if len(ids) != 1 {
		t.Fatalf("%s resolves to %d targets", leaf, len(ids))
	}
	ly, ok := w.TestRender(nil).FindByID(ids[0])
	if !ok || ly.Shape == nil {
		t.Fatalf("%s has no layout", leaf)
	}
	s := ly.Shape
	t.Logf("%s x=%.1f y=%.1f w=%.1f h=%.1f", leaf, s.X, s.Y, s.Width, s.Height)
	if s.Width <= 0 || s.Height <= 0 || s.X < 0 || s.Y < 0 || s.X+s.Width > width || s.Y+s.Height > height {
		t.Fatalf("%s is outside %.0fx%.0f editor", leaf, width, height)
	}
	return bookmarkRect{s.X, s.Y, s.Width, s.Height}
}

func TestBookmarkConnectionMethodLayout(t *testing.T) {
	for _, lang := range []string{"en", "zh-CN", "zh-TW"} {
		t.Run(lang, func(t *testing.T) {
			i18n.SetLanguage(lang)
			var sshHost, sshSave bookmarkRect
			for _, proto := range []string{"ssh", "sftp", "serial"} {
				t.Run(proto, func(t *testing.T) {
					st := &State{Editing: true, ActiveTab: tabConnection, Draft: emptySSHBookmark(bookmark.DefaultGroupName, 1)}
					if st.Draft.Protocol != "ssh" {
						t.Fatal("new bookmark does not default to SSH")
					}
					st.Draft.Host, st.Draft.User = "files.example.invalid", "files-user"
					switchProtocol(&st.Draft, proto)
					w := gui.NewTestWindow(t, gui.WindowCfg{Width: 800, Height: 660, State: st})
					w.SetView(func(win *gui.Window) gui.View { return editor(win, &Deps{}) })
					bookmarkSavePreview(t, w, "bookmark-method-"+lang+"-"+proto)
					label := bookmarkGeometry(t, w, "bm-connection-method", 800, 660)
					selector := bookmarkGeometry(t, w, "bm-proto", 800, 660)
					save := bookmarkGeometry(t, w, "bm-save", 800, 660)
					if label.y+label.h > selector.y || selector.x != label.x {
						t.Fatal("connection method label overlaps or misaligns with selector")
					}
					if proto != "serial" {
						host := bookmarkGeometry(t, w, "bm-host", 800, 660)
						user := bookmarkGeometry(t, w, "bm-user", 800, 660)
						proxy := bookmarkGeometry(t, w, "bm-proxy-mode", 800, 660)
						if host.y < selector.y+selector.h || user.y <= host.y || proxy.y+proxy.h > save.y || host.x != user.x || host.w != user.w {
							t.Fatal("SSH/SFTP fields overlap or lose alignment")
						}
						if proto == "ssh" {
							sshHost, sshSave = host, save
						} else if host != sshHost || save != sshSave {
							t.Fatal("SFTP connection field or footer geometry differs from SSH")
						}
					} else {
						device := bookmarkGeometry(t, w, "bm-serial-dev", 800, 660)
						baud := bookmarkGeometry(t, w, "bm-serial-baud", 800, 660)
						flow := bookmarkGeometry(t, w, "bm-serial-flow", 800, 660)
						if device.y < selector.y+selector.h || baud.y <= device.y || flow.y+flow.h > save.y || device.x != baud.x || device.w != baud.w {
							t.Fatal("serial connection fields overlap or lose alignment")
						}
					}
				})
			}
		})
	}
}

func TestSFTPBookmarkHidesTerminalTabKeepsAuthentication(t *testing.T) {
	i18n.SetLanguage("zh-CN")
	st := &State{Editing: true, ActiveTab: tabSession, Draft: bookmark.Bookmark{Protocol: "sftp", Title: "files"}}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 800, Height: 660, State: st})
	w.SetView(func(win *gui.Window) gui.View { return editor(win, &Deps{}) })
	w.TestRender(nil)
	if st.ActiveTab != tabConnection {
		t.Fatal("SFTP restored a terminal-only tab")
	}
	tabs := w.ResolveID("bm-tabs")[0]
	if _, ok := w.TestRender(nil).FindByID(gui.ScopeID(tabs, "tab", tabSession)); ok {
		t.Fatal("SFTP editor offers a terminal session tab")
	}
	clickBookmarkSegment(t, w, "bm-tabs", 2)
	if st.ActiveTab != tabAuth || len(w.ResolveID("bm-password")) != 1 || len(w.ResolveID("bm-app-key")) != 1 {
		t.Fatal("SFTP editor lost SSH authentication controls")
	}
	for _, leaf := range []string{"bm-term", "bm-startup", "bm-env", "bm-session-charset"} {
		if len(w.ResolveID(leaf)) != 0 {
			t.Fatalf("SFTP editor renders terminal field %s", leaf)
		}
	}
	bookmarkSavePreview(t, w, "bookmark-sftp-authentication")
	bookmarkGeometry(t, w, "bm-password", 800, 660)
	bookmarkGeometry(t, w, "bm-app-key", 800, 660)
	bookmarkGeometry(t, w, "bm-save", 800, 660)
}
