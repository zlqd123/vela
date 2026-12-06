//go:build windows

package filedrag

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestClipboardCOMMediumLifetimeAndSetDataOwnership(t *testing.T) {
	api, err := NewFileClipboard()
	if err != nil {
		t.Fatal(err)
	}
	c := api.(*nativeFileClipboard)
	defer c.Close()
	var moved, released atomic.Int32
	_, err = c.invoke(func() (ClipboardSnapshot, error) {
		d := &clipboardData{offer: ClipboardOffer{Paths: []string{filepath.Join(t.TempDir(), "文件😀.txt")}, Token: "pure-token", Move: true}, callbacks: clipboardCallbacks{move: true, onMove: func() { moved.Add(1) }, onRelease: func() { released.Add(1) }}}
		d.vtbl = &clipboardDataVtbl[0]
		c.root(&d.clipboardCOM, d)
		this := uintptr(unsafe.Pointer(d))
		f := hdropFormat
		var medium stgMedium
		if hr := uint32(clipboardCOMCall(this, slotGetData, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&medium)))); hr != hrOK {
			return ClipboardSnapshot{}, clipboardHR("GetData", hr)
		}
		if medium.pUnk == 0 || d.refs.Load() != 2 {
			return ClipboardSnapshot{}, fmt.Errorf("medium did not retain source: pUnk=%#x refs=%d medium=%+v", medium.pUnk, d.refs.Load(), medium)
		}
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data, uint32(EffectMove))
		for _, release := range []uintptr{0, 1, 1} {
			h := clipboardBytesGlobal(data)
			m := stgMedium{tyMed: tymedHglobal, hGlobal: h}
			effectFormat := formatEtc{format: c.performed, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
			hr := uint32(clipboardCOMCall(this, slotSetData, uintptr(unsafe.Pointer(&effectFormat)), uintptr(unsafe.Pointer(&m)), release))
			if hr != hrOK {
				return ClipboardSnapshot{}, clipboardHR("four-argument SetData", hr)
			}
			if release == 0 {
				if clipboardCall(cbGlobalSize, h) == 0 {
					return ClipboardSnapshot{}, errors.New("borrowed medium freed")
				}
				clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&m)))
			} else if m.hGlobal != 0 || m.pUnk != 0 {
				return ClipboardSnapshot{}, errors.New("owned medium not released")
			}
		}
		if refs := clipboardRelease(this); refs != 1 {
			return ClipboardSnapshot{}, fmt.Errorf("source refs after early release=%d", refs)
		}
		if released.Load() != 0 {
			return ClipboardSnapshot{}, errors.New("offer released before medium consumer")
		}
		clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&medium)))
		return ClipboardSnapshot{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for moved.Load() != 1 || released.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("move=%d release=%d", moved.Load(), released.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

// This opt-in is the only test that replaces the system clipboard. The original
// IDataObject is retained/restored on exactly the same pumped STA, even if an
// assertion fails. All Shell input/output files live under the parent's TempDir.
func TestClipboardSystemCrossProcessShell(t *testing.T) {
	if os.Getenv("VELA_NATIVE_CLIPBOARD_TEST") != "1" {
		t.Skip("set VELA_NATIVE_CLIPBOARD_TEST=1 for saved/restored system clipboard and cross-process Shell tests")
	}
	if os.Getenv("VELA_CLIPBOARD_CHILD") == "1" {
		clipboardShellChild(t)
		return
	}
	api, err := NewFileClipboard()
	if err != nil {
		t.Fatal(err)
	}
	c := api.(*nativeFileClipboard)
	var original uintptr
	_, err = c.invoke(func() (ClipboardSnapshot, error) {
		var saveErr error
		original, saveErr = clipboardTestSaveOriginal()
		return ClipboardSnapshot{}, saveErr
	})
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, restoreErr := c.invoke(func() (ClipboardSnapshot, error) {
			hr := uint32(clipboardCall(cbOleSet, original))
			if original != 0 {
				defer comRelease(original)
			}
			if hr != hrOK {
				return ClipboardSnapshot{}, clipboardHR("restore original clipboard", hr)
			}
			if original != 0 {
				if hr := uint32(clipboardCall(cbOleFlush)); hr != hrOK {
					return ClipboardSnapshot{}, clipboardHR("flush restored original clipboard", hr)
				}
			}
			return ClipboardSnapshot{}, nil
		})
		if restoreErr != nil {
			t.Errorf("clipboard restore: %v", restoreErr)
		}
		if err := c.Close(); err != nil {
			t.Errorf("clipboard close: %v", err)
		}
	})
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprint(move), func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "源目录😀")
			target := filepath.Join(root, "目标目录")
			if err := os.MkdirAll(source, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(target, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(source, "文件.txt")
			want := []byte("Vela cross-process system clipboard bytes\r\n")
			if err := os.WriteFile(file, want, 0600); err != nil {
				t.Fatal(err)
			}
			var moved, released atomic.Int32
			snap, err := c.Publish(ClipboardOffer{Paths: []string{source}, Move: move, Token: "native-shell-owner", OnMove: func() { moved.Add(1) }, OnRelease: func() { released.Add(1) }})
			if err != nil {
				t.Fatal(err)
			}
			read, err := c.Read()
			if err != nil || !sameClipboard(snap, read) {
				t.Fatalf("roundtrip=%+v expected=%+v err=%v", read, snap, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClipboardSystemCrossProcessShell$", "-test.v", "-test.timeout=40s")
			cmd.Env = append(os.Environ(), "VELA_CLIPBOARD_CHILD=1", "VELA_CLIPBOARD_TARGET="+target, "VELA_CLIPBOARD_MOVE="+fmt.Sprint(move), "VELA_CLIPBOARD_SOURCE="+source)
			output, err := cmd.CombinedOutput()
			t.Logf("cross-process Shell output:\n%s", output)
			if err != nil {
				t.Fatalf("Shell child: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(target, filepath.Base(source), filepath.Base(file)))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("destination=%q err=%v", got, err)
			}
			_, sourceErr := os.Stat(file)
			if move && !os.IsNotExist(sourceErr) {
				t.Fatalf("MOVE source remains: %v", sourceErr)
			}
			if !move && sourceErr != nil {
				t.Fatalf("COPY removed source: %v", sourceErr)
			}
			deadline := time.Now().Add(5 * time.Second)
			for move && moved.Load() != 1 {
				if time.Now().After(deadline) {
					t.Fatalf("MOVE acknowledgements=%d", moved.Load())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !move && moved.Load() != 0 {
				t.Fatalf("COPY fired move callback %d", moved.Load())
			}
			// Explicitly replace with non-file Unicode text; stale completion and
			// clear must not acknowledge/delete that newer clipboard generation.
			_, err = c.invoke(func() (ClipboardSnapshot, error) {
				return ClipboardSnapshot{}, clipboardTestSetText("new clipboard 文本")
			})
			if err != nil {
				t.Fatal(err)
			}
			newer, err := c.Read()
			if err != nil || len(newer.Paths) != 0 || newer.Sequence == snap.Sequence {
				t.Fatalf("new text=%+v err=%v", newer, err)
			}
			if err := c.Clear(snap); !errors.Is(err, ErrClipboardChanged) {
				t.Fatalf("stale clear=%v", err)
			}
			if err := c.Complete(snap, EffectMove); !errors.Is(err, ErrClipboardChanged) {
				t.Fatalf("stale completion=%v", err)
			}
			old := snap.Sequence
			if _, err := c.Publish(ClipboardOffer{Paths: []string{target}, ExpectedSequence: &old}); !errors.Is(err, ErrClipboardChanged) {
				t.Fatalf("stale publish=%v", err)
			}
			deadline = time.Now().Add(5 * time.Second)
			for released.Load() != 1 {
				if time.Now().After(deadline) {
					t.Fatalf("release callbacks=%d", released.Load())
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	t.Run("external-cut-complete", func(t *testing.T) {
		root := t.TempDir()
		source := filepath.Join(root, "外部剪切😀.txt")
		destination := filepath.Join(root, "已粘贴.txt")
		if err := os.WriteFile(source, []byte("external Shell cut completion"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := c.invoke(func() (ClipboardSnapshot, error) {
			var external uintptr
			if hr := uint32(clipboardCall(shell32.NewProc("SHCreateDataObject"), 0, 0, 0, 0, uintptr(unsafe.Pointer(&iidIDataObject)), uintptr(unsafe.Pointer(&external)))); hr != hrOK {
				return ClipboardSnapshot{}, clipboardHR("external Shell data object", hr)
			}
			defer comRelease(external)
			format := hdropFormat
			medium := stgMedium{tyMed: tymedHglobal, hGlobal: clipboardBytesGlobal(clipboardTestDrop([]string{source}))}
			if medium.hGlobal == 0 {
				return ClipboardSnapshot{}, errors.New("external CF_HDROP allocation failed")
			}
			if hr := uint32(clipboardCOMCall(external, slotSetData, uintptr(unsafe.Pointer(&format)), uintptr(unsafe.Pointer(&medium)), 1)); hr != hrOK {
				clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&medium)))
				return ClipboardSnapshot{}, clipboardHR("external Shell CF_HDROP", hr)
			}
			if err := clipboardSetEffect(external, c.preferred, EffectMove); err != nil {
				return ClipboardSnapshot{}, err
			}
			if hr := uint32(clipboardCall(cbOleSet, external)); hr != hrOK {
				return ClipboardSnapshot{}, clipboardHR("publish external Shell cut", hr)
			}
			return ClipboardSnapshot{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := c.Read()
		if err != nil || !snapshot.Move || snapshot.Token != "" || len(snapshot.Paths) != 1 || snapshot.Paths[0] != source {
			t.Fatalf("external cut snapshot=%+v err=%v", snapshot, err)
		}
		// Complete acknowledges a transfer already performed by the importer.
		if err := os.Rename(source, destination); err != nil {
			t.Fatal(err)
		}
		if err := c.Complete(snapshot, EffectMove); err != nil {
			t.Fatalf("external cut Complete(MOVE): %v", err)
		}
		after, err := c.Read()
		if err != nil || len(after.Paths) != 0 {
			t.Fatalf("external cut clipboard not cleared: %+v err=%v", after, err)
		}
	})
}

func clipboardTestSetText(text string) error {
	class, _ := syscall.UTF16FromString("STATIC")
	hwnd := clipboardCall(user32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(&class[0])), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	// Keep this hidden owner alive until the test's STA exits after restoring
	// the original clipboard. Destroying its owning HWND here invalidates the
	// non-OLE text clipboard before OleGetClipboard can wrap it.
	if hwnd == 0 {
		return errors.New("create clipboard owner window failed")
	}
	if clipboardCall(user32.NewProc("OpenClipboard"), hwnd) == 0 {
		return errors.New("OpenClipboard(text) failed")
	}
	defer clipboardCall(user32.NewProc("CloseClipboard"))
	if clipboardCall(user32.NewProc("EmptyClipboard")) == 0 {
		return errors.New("EmptyClipboard(text) failed")
	}
	words, _ := syscall.UTF16FromString(text)
	data := make([]byte, len(words)*2)
	for i, w := range words {
		binary.LittleEndian.PutUint16(data[i*2:], w)
	}
	h := clipboardBytesGlobal(data)
	if h == 0 {
		return errors.New("text allocation failed")
	}
	if clipboardCall(user32.NewProc("SetClipboardData"), 13, h) == 0 {
		clipboardCall(globalFree, h)
		return errors.New("SetClipboardData(text) failed")
	}
	return nil
}

func clipboardShellChild(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr := uint32(clipboardCall(oleInitialize, 0)); hr != hrOK && hr != hrFalse {
		t.Fatal(clipboardHR("child OleInitialize", hr))
	}
	defer clipboardCall(oleUninitialize)
	var obj uintptr
	if hr := uint32(clipboardCall(cbOleGet, uintptr(unsafe.Pointer(&obj)))); hr != hrOK || obj == 0 {
		t.Fatalf("child OleGetClipboard=%#x object=%#x", hr, obj)
	}
	defer comRelease(obj)
	data, found, err := clipboardGetBytes(obj, cfHDrop, clipboardMaxBytes)
	if err != nil || !found {
		t.Fatalf("child CF_HDROP found=%v err=%v", found, err)
	}
	paths, err := parseClipboardDropFiles(data, clipboardANSI)
	if err != nil || len(paths) != 1 || paths[0] != os.Getenv("VELA_CLIPBOARD_SOURCE") {
		t.Fatalf("child paths=%q err=%v", paths, err)
	}
	clipboardShellDrop(t, os.Getenv("VELA_CLIPBOARD_TARGET"), obj, os.Getenv("VELA_CLIPBOARD_MOVE") == "true")
	t.Logf("cross-process OleGetClipboard and Shell folder consumed Unicode directory %q", paths[0])
}

func clipboardShellDrop(t *testing.T, targetDir string, obj uintptr, move bool) {
	t.Helper()
	iidShellItem := guid{0x43826d1e, 0xe718, 0x42ee, [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
	bhid := guid{0x3981e225, 0xf559, 0x11d3, [8]byte{0x8e, 0x3a, 0, 0xc0, 0x4f, 0x68, 0x37, 0xd5}}
	iidTarget := oleIID(0x00000122)
	path, _ := syscall.UTF16FromString(targetDir)
	var item, target uintptr
	if hr := uint32(clipboardCall(shell32.NewProc("SHCreateItemFromParsingName"), uintptr(unsafe.Pointer(&path[0])), 0, uintptr(unsafe.Pointer(&iidShellItem)), uintptr(unsafe.Pointer(&item)))); hr != hrOK {
		t.Fatal(clipboardHR("child SHCreateItemFromParsingName", hr))
	}
	defer comRelease(item)
	if hr := uint32(clipboardCOMCall(item, 3, 0, uintptr(unsafe.Pointer(&bhid)), uintptr(unsafe.Pointer(&iidTarget)), uintptr(unsafe.Pointer(&target)))); hr != hrOK {
		t.Fatal(clipboardHR("child BindToHandler", hr))
	}
	defer comRelease(target)
	keys := uintptr(8)
	want := EffectCopy
	if move {
		keys = 4
		want = EffectMove
	}
	effect := uint32(EffectCopy | EffectMove)
	args := append([]uintptr{obj, keys | mkLButton}, shellDropPointArgs(point{})...)
	args = append(args, uintptr(unsafe.Pointer(&effect)))
	if hr := uint32(clipboardCOMCall(target, 3, args...)); hr != hrOK || effect != uint32(want) {
		t.Fatalf("child DragEnter hr=%#x effect=%#x want=%#x", hr, effect, want)
	}
	effect = uint32(EffectCopy | EffectMove)
	args = append([]uintptr{obj, keys}, shellDropPointArgs(point{})...)
	args = append(args, uintptr(unsafe.Pointer(&effect)))
	if hr := uint32(clipboardCOMCall(target, 6, args...)); hr != hrOK || effect != uint32(want) && (!move || effect != 0) {
		t.Fatalf("child Drop hr=%#x effect=%#x want=%#x", hr, effect, want)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		shellDropPumpMessages()
		if _, err := os.Stat(filepath.Join(targetDir, filepath.Base(os.Getenv("VELA_CLIPBOARD_SOURCE")), "文件.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child Shell transfer timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
