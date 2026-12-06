package filedrag

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// ClipboardSnapshot identifies one clipboard generation, never a later offer.
type ClipboardSnapshot struct {
	Paths    []string
	Move     bool
	Token    string
	Sequence uint32
}

// ClipboardOffer publishes existing absolute paths. Callbacks run asynchronously
// and must dispatch UI work themselves. OnRelease may run after Close returns:
// an external process can retain the COM object while it transfers staged files.
type ClipboardOffer struct {
	Paths     []string
	Move      bool
	Token     string
	OnMove    func()
	OnRelease func()
	// ExpectedSequence prevents a completed background staging operation from
	// overwriting a clipboard the user changed while that operation was running.
	ExpectedSequence *uint32
}

// FileClipboard is a system file clipboard; plain text is never treated as paths.
type FileClipboard interface {
	Read() (ClipboardSnapshot, error)
	Publish(ClipboardOffer) (ClipboardSnapshot, error)
	Complete(ClipboardSnapshot, Effect) error
	Clear(ClipboardSnapshot) error
	Close() error
}

var (
	ErrClipboardChanged     = errors.New("filedrag: clipboard changed")
	ErrClipboardClosed      = errors.New("filedrag: clipboard closed")
	ErrClipboardUnsupported = errors.New("filedrag: system file clipboard unsupported")
)

const (
	clipboardMaxBytes = 16 << 20
	clipboardMaxPaths = 32768
	clipboardMaxToken = 4096
)

func cloneClipboardOffer(in ClipboardOffer) (ClipboardOffer, error) {
	if len(in.Paths) == 0 || len(in.Paths) > clipboardMaxPaths {
		return ClipboardOffer{}, errors.New("filedrag: invalid clipboard path count")
	}
	if len(in.Token) > clipboardMaxToken || strings.ContainsRune(in.Token, 0) || !utf8.ValidString(in.Token) {
		return ClipboardOffer{}, errors.New("filedrag: invalid clipboard token")
	}
	out := in
	out.Paths = make([]string, len(in.Paths))
	size := 22
	for i, path := range in.Paths {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || !utf8.ValidString(path) {
			return ClipboardOffer{}, fmt.Errorf("filedrag: clipboard path %d is not a valid absolute path", i)
		}
		size += (len(utf16.Encode([]rune(path))) + 1) * 2
		if size > clipboardMaxBytes {
			return ClipboardOffer{}, errors.New("filedrag: clipboard paths exceed size limit")
		}
		out.Paths[i] = strings.Clone(path)
	}
	out.Token = strings.Clone(in.Token)
	if in.ExpectedSequence != nil {
		sequence := *in.ExpectedSequence
		out.ExpectedSequence = &sequence
	}
	return out, nil
}

// parseClipboardDropFiles validates bounded DROPFILES storage before decoding.
// ANSI lists use Windows' active codepage through the supplied decoder.
func parseClipboardDropFiles(data []byte, ansi func([]byte) (string, error)) ([]string, error) {
	bad := errors.New("filedrag: malformed CF_HDROP")
	if len(data) < 22 || len(data) > clipboardMaxBytes {
		return nil, bad
	}
	offset := int(binary.LittleEndian.Uint32(data[:4]))
	if offset < 20 || offset >= len(data) {
		return nil, bad
	}
	wide := binary.LittleEndian.Uint32(data[16:20]) != 0
	var paths []string
	if wide {
		if offset%2 != 0 || (len(data)-offset)%2 != 0 {
			return nil, bad
		}
		var words []uint16
		for i := offset; i+1 < len(data); i += 2 {
			word := binary.LittleEndian.Uint16(data[i : i+2])
			if word != 0 {
				words = append(words, word)
				continue
			}
			if len(words) == 0 {
				return paths, nil
			}
			for j := 0; j < len(words); j++ {
				if words[j] >= 0xd800 && words[j] <= 0xdbff {
					j++
					if j >= len(words) || words[j] < 0xdc00 || words[j] > 0xdfff {
						return nil, bad
					}
				} else if words[j] >= 0xdc00 && words[j] <= 0xdfff {
					return nil, bad
				}
			}
			path := string(utf16.Decode(words))
			if !filepath.IsAbs(path) || len(paths) >= clipboardMaxPaths {
				return nil, bad
			}
			paths = append(paths, path)
			words = words[:0]
		}
	} else if ansi != nil {
		start := offset
		for i := offset; i < len(data); i++ {
			if data[i] != 0 {
				continue
			}
			if i == start {
				return paths, nil
			}
			path, err := ansi(data[start:i])
			if err != nil || !filepath.IsAbs(path) || len(paths) >= clipboardMaxPaths {
				return nil, bad
			}
			paths = append(paths, path)
			start = i + 1
		}
	}
	return nil, bad
}

func sameClipboard(a, b ClipboardSnapshot) bool {
	if a.Sequence != b.Sequence || a.Token != b.Token || a.Move != b.Move || len(a.Paths) != len(b.Paths) {
		return false
	}
	for i := range a.Paths {
		if a.Paths[i] != b.Paths[i] {
			return false
		}
	}
	return true
}

// clipboardCallbacks never deletes files itself. The owner must verify its
// staged files and source fingerprints before acting on a confirmed move.
type clipboardCallbacks struct {
	move              bool
	onMove, onRelease func()
	moved, released   sync.Once
}

func (c *clipboardCallbacks) confirm(effect Effect) {
	if c.move && effect == EffectMove {
		c.moved.Do(func() {
			if c.onMove != nil {
				go c.onMove()
			}
		})
	}
}

func (c *clipboardCallbacks) release() {
	c.released.Do(func() {
		if c.onRelease != nil {
			go c.onRelease()
		}
	})
}
