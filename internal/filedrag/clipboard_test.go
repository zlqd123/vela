package filedrag

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
)

func clipboardTestDrop(paths []string) []byte {
	words := []uint16{}
	for _, path := range paths {
		words = append(words, utf16.Encode([]rune(path))...)
		words = append(words, 0)
	}
	words = append(words, 0)
	data := make([]byte, 20+2*len(words))
	binary.LittleEndian.PutUint32(data, 20)
	binary.LittleEndian.PutUint32(data[16:], 1)
	for i, word := range words {
		binary.LittleEndian.PutUint16(data[20+i*2:], word)
	}
	return data
}

func TestClipboardDropFilesBoundedUnicodeAndMalformed(t *testing.T) {
	root := t.TempDir()
	paths := []string{filepath.Join(root, "中文😀", "文件.txt"), filepath.Join(root, "目录")}
	got, err := parseClipboardDropFiles(clipboardTestDrop(paths), nil)
	if err != nil || len(got) != 2 || got[0] != paths[0] || got[1] != paths[1] {
		t.Fatalf("paths=%q err=%v", got, err)
	}
	good := clipboardTestDrop(paths)
	badOffset := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(badOffset, 0xffffffff)
	badSurrogate := clipboardTestDrop(paths)
	binary.LittleEndian.PutUint16(badSurrogate[20:], 0xd800)
	binary.LittleEndian.PutUint16(badSurrogate[22:], 0x41)
	for _, bad := range [][]byte{nil, good[:19], good[:len(good)-2], badOffset, badSurrogate, clipboardTestDrop([]string{"relative.txt"})} {
		if _, err := parseClipboardDropFiles(bad, nil); err == nil {
			t.Fatalf("accepted malformed CF_HDROP of %d bytes", len(bad))
		}
	}
}

func TestClipboardOfferClonesAndRejectsUnsafePaths(t *testing.T) {
	paths := []string{filepath.Join(t.TempDir(), "file.txt")}
	seq := uint32(42)
	offer, err := cloneClipboardOffer(ClipboardOffer{Paths: paths, Token: "owner", ExpectedSequence: &seq})
	if err != nil {
		t.Fatal(err)
	}
	paths[0] = "mutated"
	seq++
	if offer.Paths[0] == paths[0] || *offer.ExpectedSequence != 42 {
		t.Fatal("offer did not clone inputs")
	}
	for _, path := range []string{"", "relative", "C:relative", "/tmp/a\x00b"} {
		if runtime.GOOS != "windows" && path == "C:relative" {
			continue
		}
		if _, err := cloneClipboardOffer(ClipboardOffer{Paths: []string{path}}); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	if _, err := cloneClipboardOffer(ClipboardOffer{Paths: offer.Paths, Token: "bad\x00token"}); err == nil {
		t.Fatal("accepted NUL token")
	}
}

func TestClipboardCallbacksMoveAndReleaseOnce(t *testing.T) {
	var moved, released atomic.Int32
	c := clipboardCallbacks{move: true, onMove: func() { moved.Add(1) }, onRelease: func() { released.Add(1) }}
	for _, effect := range []Effect{EffectNone, EffectCopy, EffectLink, EffectCopy | EffectMove} {
		c.confirm(effect)
	}
	time.Sleep(time.Millisecond)
	if moved.Load() != 0 {
		t.Fatal("non-MOVE confirmed move")
	}
	for range 5 {
		c.confirm(EffectMove)
		c.release()
	}
	deadline := time.Now().Add(time.Second)
	for moved.Load() != 1 || released.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("callbacks move=%d release=%d", moved.Load(), released.Load())
		}
		time.Sleep(time.Millisecond)
	}
	copyOnly := clipboardCallbacks{onMove: func() { moved.Add(1) }}
	copyOnly.confirm(EffectMove)
	time.Sleep(time.Millisecond)
	if moved.Load() != 1 {
		t.Fatal("COPY offer accepted MOVE acknowledgement")
	}
}
