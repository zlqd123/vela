package app

import (
	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/bookmark"
)

// SetBookmarkSaver connects quick forms to the shared bookmark editor.
func (c *Controller) SetBookmarkSaver(open func(bookmark.Bookmark)) {
	c.mu.Lock()
	c.onSaveBookmark = open
	c.mu.Unlock()
}

// SaveBookmark forwards an in-memory snapshot; the editor owns validation,
// vault unlock and encrypted persistence after the user reviews it.
func (c *Controller) SaveBookmark(draft bookmark.Bookmark) {
	c.mu.Lock()
	open := c.onSaveBookmark
	c.mu.Unlock()
	if open == nil {
		applog.L().Error("bookmark save editor is not configured")
		return
	}
	open(draft)
}
