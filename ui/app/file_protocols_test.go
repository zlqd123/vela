package app

import (
	"testing"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
	filesui "github.com/ilaziness/vela/ui/protocol/files"
)

func TestFileProtocolReconnectOwnership(t *testing.T) {
	c := &Controller{}
	payload := filesui.Payload{Host: "http://files.example:35124/dav/", Port: 35124, User: "reader", Password: "secret"}
	var previous string
	for _, mode := range []termio.Protocol{termio.ProtocolFTP, termio.ProtocolWebDAV} {
		req := reconnectReq{draft: protocol.Draft{Protocol: mode, Payload: payload}}
		got := c.sftpOwnerKey(req)
		if got == "" || got == previous {
			t.Fatal("file protocols must have distinct queue ownership")
		}
		previous = got
		req.draft.Payload = &payload
		if c.sftpOwnerKey(req) != got {
			t.Fatal("pointer draft changed queue ownership")
		}
		req.bookmarkID = "saved-files"
		if c.sftpOwnerKey(req) != "saved-files" {
			t.Fatal("saved files lost stable bookmark ownership")
		}
		draft := fileBookmarkDraft(bookmark.Bookmark{Protocol: string(mode), Host: payload.Host, Port: payload.Port, User: payload.User, Password: payload.Password})
		p, ok := draft.Payload.(filesui.Payload)
		if !ok || draft.Protocol != mode || p != payload {
			t.Fatal("saved file bookmark lost endpoint or credentials")
		}
	}
}
