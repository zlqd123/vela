package bookmarks

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/database"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
	"github.com/ilaziness/vela/ui/protocol"
	serialui "github.com/ilaziness/vela/ui/protocol/serial"
	sshui "github.com/ilaziness/vela/ui/protocol/ssh"
)

func TestQuickFormSaveReviewsAndPersistsBookmark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leaf  string
		form  protocol.FormFactory
		draft protocol.Draft
	}{
		{"ssh", "ssh-save", sshui.Form, protocol.Draft{Protocol: termio.ProtocolSSH, Payload: &sshui.Payload{
			Host: "quick.example.invalid", Port: 2222, User: "quick-user", Password: "quick-test-secret",
		}}},
		{"sftp", "ssh-save", sshui.Form, protocol.Draft{Protocol: termio.ProtocolSFTP, Payload: &sshui.Payload{
			Host: "quick.example.invalid", Port: 2222, User: "quick-user", Password: "quick-test-secret",
		}}},
		{"serial", "serial-save", func(bus protocol.Bus, draft *protocol.Draft) gui.View {
			return serialui.Form(bus, draft, nil)
		}, protocol.Draft{Protocol: termio.ProtocolSerial, Payload: &serialui.Payload{
			Device: "COM7", BaudRate: 115200,
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, d, st, dir := newBookmarkSaveWindow(t)
			st.clearSelection()
			ctrl := app.NewController(nil, nil, zap.NewNop())
			ctrl.SetBookmarkSaver(func(b bookmark.Bookmark) { reviewDraft(manager, b) })
			quick := gui.NewTestWindow(t, gui.WindowCfg{Width: 700, Height: 600, State: &app.State{}})
			ctrl.SetWindow(quick)
			quick.SetView(func(*gui.Window) gui.View { return tc.form(ctrl, &tc.draft) })
			quick.TestStep(0)
			quick.TestRender(nil)
			saveClick(t, quick, tc.leaf)
			manager.TestRender(nil)
			if !st.Editing || !st.Dirty || st.Draft.ID != "" || st.Draft.Protocol != tc.name {
				t.Fatal("quick save did not open a new editable bookmark")
			}
			if st.Draft.GroupName != bookmark.DefaultGroupName || st.Draft.Title == "" {
				t.Fatal("quick save did not supply an editable title and default group")
			}
			if tc.name == "ssh" || tc.name == "sftp" {
				if st.Draft.Host != "quick.example.invalid" || st.Draft.Port != 2222 || st.Draft.User != "quick-user" || st.Draft.Password != "quick-test-secret" {
					t.Fatal("SSH form snapshot was not preserved")
				}
				tc.draft.Payload.(*sshui.Payload).Host = "later.example.invalid"
				if st.Draft.Host != "quick.example.invalid" {
					t.Fatal("editor draft aliases the quick form")
				}
			} else if st.Draft.SerialDevice != "COM7" || st.Draft.BaudRate != 115200 {
				t.Fatal("serial form snapshot was not preserved")
			}
			assertNoSavedBookmarks(t, d)
			nameID := manager.ResolveID("bm-title")[0]
			if err := manager.TestKey(nameID, gui.KeyA, gui.ModCtrl); err != nil {
				t.Fatal(err)
			}
			saveType(t, manager, "bm-title", "reviewed-"+tc.name)
			saveClick(t, manager, "bm-save")
			if !manager.DialogIsVisible() {
				t.Fatal("saving a quick draft did not require vault unlock")
			}
			saveType(t, manager, "vault-unlock-input", "quick-test-master")
			saveClick(t, manager, "vault-unlock-ok")
			waitBookmarkSave(t, manager, st)
			if st.Dirty || st.Draft.ID == "" {
				t.Fatal("reviewed quick draft did not persist")
			}
			id := st.Draft.ID
			if err := d.DB.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := database.NewDatabase(dir, zap.NewNop())
			if err := reopened.Initialize(); err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			svc := bookmark.New(zap.NewNop(), reopened, func(string) (string, error) { return "quick-test-master", nil }, nil, nil, nil, nil)
			got, err := svc.GetDecrypted(id)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != "reviewed-"+tc.name || got.Protocol != tc.name {
				t.Fatal("reviewed quick draft did not survive database reopen")
			}
			if (tc.name == "ssh" || tc.name == "sftp") && got.Password != "quick-test-secret" {
				t.Fatal("encrypted quick SSH password did not survive reopen")
			}
			if tc.name == "serial" && (got.SerialDevice != "COM7" || got.BaudRate != 115200) {
				t.Fatal("quick serial settings did not survive reopen")
			}
		})
	}
}

func TestBookmarkManagerValidationCanRetry(t *testing.T) {
	w, d, st, _ := newBookmarkSaveWindow(t)
	d.Vault.Set("test-master-password")
	st.Draft.Title = ""
	w.TestRender(nil)
	saveClick(t, w, "bm-save")
	if st.Busy || !st.Dirty || st.Draft.ID != "" {
		t.Fatal("validation failure did not preserve a retryable draft")
	}
	assertNoSavedBookmarks(t, d)
	saveType(t, w, "bm-title", "fixed-title")
	saveClick(t, w, "bm-save")
	waitBookmarkSave(t, w, st)
	if st.Draft.ID == "" || st.Dirty {
		t.Fatalf("corrected draft did not save: id=%q dirty=%v busy=%v title=%q editing=%v dialog=%v", st.Draft.ID, st.Dirty, st.Busy, st.Draft.Title, st.Editing, w.DialogIsVisible())
	}
}
