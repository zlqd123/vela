//go:build !windows

package filedrag

// NewFileClipboard is available only on Windows. Callers can retain their
// existing in-application clipboard when the platform has no native backend.
func NewFileClipboard() (FileClipboard, error) { return nil, ErrClipboardUnsupported }
