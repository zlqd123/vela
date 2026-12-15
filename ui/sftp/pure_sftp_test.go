package sftpui

import (
	"testing"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/sftp"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/app"
)

func TestPureSFTPRemoteMenuKeepsFileOperations(t *testing.T) {
	w, s, ctrl := newSFTPShortcutWindow(t)
	tab := &gui.State[app.State](w).Tabs[0]
	tab.Protocol = termio.ProtocolSFTP
	ctrl.SFTPCopyRemote(w, tab.SessID, []string{"/remote/copied.txt"})
	ids := menuIDs(remoteItemMenu(ctrl, tab, s, sftp.FileInfo{Name: "file.txt"}).Items)
	for _, id := range []string{"copy", "cut", "paste", "edit", "download", "delete", "rename", "chmod", "chown", "copy_path", "newfile", "newfolder", "uploadfile", "uploadfolder"} {
		if !ids[id] {
			t.Errorf("pure SFTP missing file action %q", id)
		}
	}
	for _, id := range []string{"compress", "decompress"} {
		if ids[id] {
			t.Errorf("pure SFTP exposes exec action %q", id)
		}
	}
}

func TestPureSFTPEscapeKeepsFileStage(t *testing.T) {
	w, _, _ := newSFTPShortcutWindow(t)
	st := gui.State[app.State](w)
	st.Tabs[0].Protocol = termio.ProtocolSFTP
	st.Tabs[0].SFTPOpen = true
	panel := testFileLayout(t, w, app.SFTPPanelID)
	if err := w.TestFocus(panel.Shape.ID); err != nil {
		t.Fatal(err)
	}
	sftpTestKey(w, gui.KeyEscape, 0)
	if !st.Tabs[0].SFTPOpen || !w.IsFocus(panel.Shape.ID) {
		t.Fatal("Escape closed or unfocused the pure SFTP file stage")
	}
}
func TestFTPWebDAVMenusHideUnsupportedOperations(t *testing.T) {
	for _, mode := range []termio.Protocol{termio.ProtocolFTP, termio.ProtocolWebDAV} {
		t.Run(string(mode), func(t *testing.T) {
			w, s, ctrl := newSFTPShortcutWindow(t)
			tab := &gui.State[app.State](w).Tabs[0]
			tab.Protocol = mode
			ids := menuIDs(remoteItemMenu(ctrl, tab, s, sftp.FileInfo{Name: "file.txt"}).Items)
			for _, id := range []string{"copy", "cut", "edit", "download", "delete", "rename", "copy_path", "newfile", "newfolder", "uploadfile", "uploadfolder"} {
				if !ids[id] {
					t.Errorf("%s missing file action %s", mode, id)
				}
			}
			for _, id := range []string{"compress", "decompress", "chmod", "chown"} {
				if ids[id] {
					t.Errorf("%s exposes unsupported %s", mode, id)
				}
			}
		})
	}
}
