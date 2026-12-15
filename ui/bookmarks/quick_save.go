package bookmarks

import (
	"strings"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/i18n"
)

// reviewDraft preserves any existing unsaved edit before replacing the form.
func reviewDraft(w *gui.Window, b bookmark.Bookmark) {
	confirmIfDirty(w, func() {
		st := gui.State[State](w)
		b.ID = ""
		if passwordFileProtocol(b.Protocol) {
			clearSerialFields(&b)
			clearFileSSHOptions(&b)
			if b.Port == 0 {
				b.Port = defaultFilePort(b.Protocol, b.Host)
			}
		}
		if b.GroupName == "" {
			b.GroupName = currentGroupName(st)
		}
		if strings.TrimSpace(b.Title) == "" {
			b.Title = strings.TrimSpace(b.Host)
			if b.Protocol == "serial" {
				b.Title = strings.TrimSpace(b.SerialDevice)
			}
			if b.Title == "" {
				b.Title = i18n.Tf("bookmark.new", groupBookmarkCount(st, b.GroupName)+1)
			}
		}
		loadDraftFromBookmark(st, b)
		st.HasPassword = false
		st.HasKeyPassword = false
		st.HasProxyPass = false
		st.TagDraft = ""
		st.SelKind = selGroup
		st.SelID = b.GroupName
		st.Dirty = true
	})
}
