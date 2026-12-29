package bookmarks

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/i18n"
)

func TestFileBookmarkSelectorSaveAndPasswordMask(t *testing.T) {
	for _, tc := range []struct {
		proto, host string
		index, port int
	}{
		{"ftp", "files.example.invalid", 2, 21},
		{"webdav", "https://files.example.invalid/dav/base/", 3, 443},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			w, d, st, _ := newBookmarkSaveWindow(t)
			st.ActiveTab = tabConnection
			st.Draft.Host = tc.host
			st.Draft.PrivateKey, st.Draft.PrivateKeyPassword, st.Draft.Certificate = "old-key", "old-key-secret", "old-cert"
			st.Draft.ProxyJumpID, st.Draft.ProxyPassword, st.Draft.ForwardAgent = "old-jump", "old-proxy-secret", true
			st.EnvText = "invalid terminal environment"
			w.TestRender(nil)
			clickBookmarkSegment(t, w, "bm-proto", tc.index)
			if st.Draft.Protocol != tc.proto || st.Draft.Host != tc.host || st.Draft.Port != tc.port || st.Draft.Password != "test-login-secret" || st.Draft.ProxyMode != "none" || st.Draft.ProxyJumpID != "" || st.Draft.PrivateKey != "" || st.Draft.Certificate != "" || st.Draft.ForwardAgent || st.EnvText != "" {
				t.Fatal("switching file protocol lost shared credentials or retained SSH settings")
			}
			saveClick(t, w, "bm-save")
			if !w.DialogIsVisible() {
				t.Fatal("file bookmark save skipped Vault unlock")
			}
			saveType(t, w, "vault-unlock-input", "file-master")
			saveClick(t, w, "vault-unlock-ok")
			waitBookmarkSave(t, w, st)
			if st.Draft.ID == "" || st.Dirty || !st.HasPassword || st.HasKeyPassword || st.HasProxyPass || st.Draft.Password != bookmark.PasswordMask {
				t.Fatal("file save did not reload a masked editable bookmark")
			}
			stored, err := d.DB.BookmarkRepo.GetBookmarkByID(st.Draft.ID)
			if err != nil || stored.Password == "test-login-secret" || stored.PrivateKeyPassword != "" || stored.ProxyPassword != "" {
				t.Fatal("file save did not protect login password or clear SSH secrets")
			}
			st.Draft.Title = "edited-" + tc.proto
			saveClick(t, w, "bm-save")
			waitBookmarkSave(t, w, st)
			updated, err := d.DB.BookmarkRepo.GetBookmarkByID(st.Draft.ID)
			if err != nil || updated.Password != stored.Password {
				t.Fatal("untouched password mask rewrote encrypted secret")
			}
			got, err := d.Bookmarks.GetDecrypted(st.Draft.ID)
			if err != nil || got.Password != "test-login-secret" || got.Protocol != tc.proto || got.Host != tc.host || got.Port != tc.port {
				t.Fatalf("file bookmark round trip failed: %v", err)
			}
		})
	}
}

func TestFileBookmarkEditorLayout(t *testing.T) {
	for _, lang := range []string{"en", "zh-CN", "zh-TW"} {
		t.Run(lang, func(t *testing.T) {
			i18n.SetLanguage(lang)
			for _, key := range []string{"session.protocol.ftp", "session.protocol.webdav", "bookmark.field.webdav_url", "bookmark.field.webdav_url_placeholder", "bookmark.proxy_unsupported", "bookmark.webdav_url_invalid"} {
				if got := i18n.T(key); got == "" || got == key {
					t.Fatalf("%s has no translation for %s", lang, key)
				}
			}
			for _, proto := range []string{"ftp", "webdav"} {
				t.Run(proto, func(t *testing.T) {
					st := &State{Editing: true, ActiveTab: tabSession, Draft: emptySSHBookmark(bookmark.DefaultGroupName, 1)}
					st.Draft.Host, st.Draft.User = "https://files.example.invalid/dav/base/", "files-user"
					switchProtocol(&st.Draft, proto)
					w := gui.NewTestWindow(t, gui.WindowCfg{Width: 520, Height: 660, State: st})
					w.SetView(func(win *gui.Window) gui.View { return editor(win, &Deps{}) })
					bookmarkSavePreview(t, w, "bookmark-file-connection-"+lang+"-"+proto)
					if st.ActiveTab != tabConnection {
						t.Fatal("file bookmark restored terminal tab")
					}
					label := bookmarkGeometry(t, w, "bm-connection-method", 520, 660)
					selector := bookmarkGeometry(t, w, "bm-proto", 520, 660)
					host := bookmarkGeometry(t, w, "bm-host", 520, 660)
					port := bookmarkGeometry(t, w, "bm-port", 520, 660)
					save := bookmarkGeometry(t, w, "bm-save", 520, 660)
					if label.y+label.h > selector.y || selector.y+selector.h > host.y || host.y+host.h > port.y || port.y+port.h > save.y || host.x != port.x || host.w != port.w {
						t.Fatal("file connection controls overlap or lose alignment")
					}
					root := w.TestRender(nil)
					segmentID := w.ResolveID("bm-proto")[0]
					previousEnd := selector.x
					for index := range 5 {
						ly, ok := root.FindByID(gui.ScopeIDN(segmentID, "opt", index))
						if !ok || ly.Shape == nil {
							t.Fatalf("protocol option %d missing", index)
						}
						s := ly.Shape
						if s.Width <= 0 || s.X < previousEnd || s.X+s.Width > selector.x+selector.w {
							t.Fatalf("protocol option %d clips or overlaps", index)
						}
						previousEnd = s.X + s.Width
					}
					for _, leaf := range []string{"bm-jump", "bm-proxy-mode", "bm-user"} {
						if len(w.ResolveID(leaf)) != 0 {
							t.Fatalf("file connection tab renders unrelated field %s", leaf)
						}
					}
					tabs := w.ResolveID("bm-tabs")[0]
					if _, ok := root.FindByID(gui.ScopeID(tabs, "tab", tabSession)); ok {
						t.Fatal("file editor offers terminal tab")
					}
					clickBookmarkSegment(t, w, "bm-tabs", 2)
					bookmarkSavePreview(t, w, "bookmark-file-auth-"+lang+"-"+proto)
					user := bookmarkGeometry(t, w, "bm-user", 520, 660)
					password := bookmarkGeometry(t, w, "bm-password", 520, 660)
					if user.y+user.h > password.y || password.y+password.h > save.y || user.x != password.x || user.w != password.w {
						t.Fatal("file authentication controls overlap or lose alignment")
					}
					for _, leaf := range []string{"bm-app-key", "bm-key-file", "bm-key-pass", "bm-cert", "bm-forward-agent", "bm-session-charset"} {
						if len(w.ResolveID(leaf)) != 0 {
							t.Fatalf("file authentication renders SSH field %s", leaf)
						}
					}
				})
			}
		})
	}
}

func TestFileBookmarkReviewQuickDraft(t *testing.T) {
	for _, tc := range []struct {
		proto, host string
		port        int
	}{{"ftp", "files.invalid", 21}, {"webdav", "https://files.invalid/dav/", 443}} {
		t.Run(tc.proto, func(t *testing.T) {
			w, _, st, _ := newBookmarkSaveWindow(t)
			st.clearSelection()
			reviewDraft(w, bookmark.Bookmark{Protocol: tc.proto, Host: tc.host, User: "user", Password: "secret", PrivateKey: "old-key", ProxyMode: "inherit", ProxyJumpID: "old-jump"})
			if !st.Editing || !st.Dirty || st.Draft.ID != "" || st.Draft.Protocol != tc.proto || st.Draft.Host != tc.host || st.Draft.Port != tc.port || st.Draft.Password != "secret" || st.Draft.Title == "" || st.Draft.PrivateKey != "" || st.Draft.ProxyMode != "none" || st.Draft.ProxyJumpID != "" {
				t.Fatal("quick-save file snapshot did not become an editable clean file bookmark")
			}
		})
	}
}
