//go:build windows

package filedrag

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestShellDropTargetCopiesFiles exercises the real filesystem Shell target,
// including its IDataObject callbacks, without moving the mouse or touching the
// clipboard. Keep this opt-in for desktop Windows runs. Isolate native crashes
// in a child so a regressed COM signature reports its complete stderr.
//
//	VELA_FILEDRAG_SHELL_DROP=1 go test ./internal/filedrag -run '^TestShellDropTargetCopiesFiles$' -count=1 -v
func TestShellDropTargetCopiesFiles(t *testing.T) {
	if os.Getenv("VELA_FILEDRAG_SHELL_DROP") != "1" {
		t.Skip("set VELA_FILEDRAG_SHELL_DROP=1 to exercise a real Windows Shell folder drop")
	}
	if os.Getenv("VELA_FILEDRAG_SHELL_DROP_CHILD") == "1" {
		shellDropTargetCopiesFiles(t, os.Getenv("VELA_FILEDRAG_SHELL_DROP_ROOT"))
		return
	}

	// The parent owns this directory even if a native crash kills the child.
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestShellDropTargetCopiesFiles$", "-test.v", "-test.timeout=45s")
	cmd.Env = append(os.Environ(),
		"VELA_FILEDRAG_SHELL_DROP_CHILD=1",
		"VELA_FILEDRAG_SHELL_DROP_ROOT="+root,
	)
	output, err := cmd.CombinedOutput()
	t.Logf("Windows Shell drop child output:\n%s", output)
	if ctx.Err() != nil {
		t.Fatalf("Windows Shell drop child timed out: %v", ctx.Err())
	}
	if err != nil {
		t.Fatalf("Windows Shell drop child failed: %v", err)
	}
}

func shellDropTargetCopiesFiles(t *testing.T, root string) {
	t.Helper()
	if root == "" || !filepath.IsAbs(root) {
		t.Fatal("the child needs the parent's absolute temporary directory")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	shellDropLogEnvironment(t, root)
	if hr := uint32(call(oleInitialize, 0)); hr != hrOK && hr != hrFalse {
		t.Fatalf("OleInitialize = %#08x", hr)
	}
	defer call(oleUninitialize)

	sourceDir, targetDir := filepath.Join(root, "source"), filepath.Join(root, "empty-target")
	for _, dir := range []string{sourceDir, targetDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(sourceDir, "vela-shell-copy.txt")
	want := []byte("Vela real Windows Shell drop regression\r\n")
	if err := os.WriteFile(file, want, 0600); err != nil {
		t.Fatal(err)
	}

	baseline := liveObjects()
	data := &dataObject{
		comObj: comObj{vtbl: &dataObjectVtbl[0]},
		files:  []string{file},
	}
	keep(&data.comObj, data)
	this := addressOf(data)
	defer func() {
		if refs := data.refs.Load(); refs != 1 {
			t.Errorf("Shell retained data object references: got %d, want our one reference", refs)
		}
		if refs := vmethod(this, 2); refs != 0 {
			t.Errorf("IDataObject::Release left %d references", refs)
		}
		runtime.KeepAlive(data)
		if got := liveObjects(); got != baseline {
			t.Errorf("live COM objects after release = %d, want baseline %d", got, baseline)
		}
	}()

	// Pass the production object and its exact production vtable to the Shell.
	// All acquired Shell interfaces are released before checking our references.
	shellDropIntoFolder(t, targetDir, this, data)
	destination := filepath.Join(targetDir, filepath.Base(file))
	deadline := time.Now().Add(10 * time.Second)
	for {
		shellDropPumpMessages()
		got, err := os.ReadFile(destination)
		if err == nil && bytes.Equal(got, want) && data.refs.Load() == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Shell copy did not finish: destination=%q bytes=%q error=%v data refs=%d", destination, got, err, data.refs.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("copy must preserve source bytes: got %q, error %v", got, err)
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(file) {
		t.Fatalf("target contains unexpected files: entries=%v error=%v", entries, err)
	}
	t.Logf("real Shell copied %d exact bytes; source retained; data refs=%d; live objects before release=%d", len(want), data.refs.Load(), liveObjects())
}

func shellDropIntoFolder(t *testing.T, targetDir string, dataPointer uintptr, data *dataObject) {
	t.Helper()
	// BHID_SFUIObject is defined in the Windows SDK's ShlGuid.h.
	// https://learn.microsoft.com/windows/win32/api/shobjidl_core/nf-shobjidl_core-ishellitem-bindtohandler
	iidShellItem := guid{0x43826d1e, 0xe718, 0x42ee, [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
	bhidSFUIObject := guid{0x3981e225, 0xf559, 0x11d3, [8]byte{0x8e, 0x3a, 0, 0xc0, 0x4f, 0x68, 0x37, 0xd5}}
	iidDropTarget := oleIID(0x00000122)
	path, err := syscall.UTF16FromString(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	var item uintptr
	hr := uint32(call(syscallProc("shell32.dll", "SHCreateItemFromParsingName"), addressOf(&path[0]), 0, addressOf(&iidShellItem), addressOf(&item)))
	runtime.KeepAlive(path)
	if hr != hrOK || item == 0 {
		t.Fatalf("SHCreateItemFromParsingName(%q) = %#08x, item=%#x", targetDir, hr, item)
	}
	defer comRelease(item)
	var target uintptr
	if hr := uint32(vmethod(item, 3, 0, addressOf(&bhidSFUIObject), addressOf(&iidDropTarget), addressOf(&target))); hr != hrOK || target == 0 {
		t.Fatalf("IShellItem::BindToHandler(BHID_SFUIObject, IID_IDropTarget) = %#08x, target=%#x", hr, target)
	}
	defer comRelease(target)
	t.Logf("obtained real Shell folder IDropTarget=%#x for %q", target, targetDir)

	const mkControl = 0x0008
	const slotDragEnter, slotDragOver, slotDragLeave, slotDrop = 3, 4, 5, 6
	effect := uint32(allowedEffects)
	enterArgs := append([]uintptr{dataPointer, mkLButton | mkControl}, shellDropPointArgs(point{})...)
	enterArgs = append(enterArgs, addressOf(&effect))
	t.Log("calling real IDropTarget::DragEnter")
	if hr := uint32(vmethod(target, slotDragEnter, enterArgs...)); hr != hrOK {
		t.Fatalf("IDropTarget::DragEnter = %#08x", hr)
	}
	dragging := true
	defer func() {
		if dragging {
			if hr := uint32(vmethod(target, slotDragLeave)); hr != hrOK {
				t.Errorf("IDropTarget::DragLeave cleanup = %#08x", hr)
			}
		}
	}()
	if effect != uint32(EffectCopy) {
		t.Fatalf("DragEnter effect = %#x, want DROPEFFECT_COPY", effect)
	}
	t.Logf("DragEnter accepted copy; data refs=%d", data.refs.Load())

	effect = uint32(allowedEffects)
	overArgs := append([]uintptr{mkLButton | mkControl}, shellDropPointArgs(point{})...)
	overArgs = append(overArgs, addressOf(&effect))
	if hr := uint32(vmethod(target, slotDragOver, overArgs...)); hr != hrOK || effect != uint32(EffectCopy) {
		t.Fatalf("IDropTarget::DragOver = %#08x, effect=%#x", hr, effect)
	}
	t.Log("DragOver accepted copy; calling real IDropTarget::Drop")

	effect = uint32(allowedEffects)
	dropArgs := append([]uintptr{dataPointer, mkControl}, shellDropPointArgs(point{})...)
	dropArgs = append(dropArgs, addressOf(&effect))
	hr = uint32(vmethod(target, slotDrop, dropArgs...))
	// Drop ends the target's drag session and releases its data reference.
	dragging = false
	if hr != hrOK || effect != uint32(EffectCopy) {
		t.Fatalf("IDropTarget::Drop = %#08x, effect=%#x", hr, effect)
	}
	t.Logf("Drop succeeded: HRESULT=%#08x effect=%#x data refs=%d", hr, effect, data.refs.Load())
}

// POINTL is passed by value: one eight-byte argument on Win64, two stack
// arguments on Win32. Do not pass a pointer to POINTL to IDropTarget methods.
func shellDropPointArgs(pt point) []uintptr {
	packed := uint64(uint32(pt.x)) | uint64(uint32(pt.y))<<32
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return []uintptr{uintptr(packed)}
	}
	return []uintptr{uintptr(uint32(pt.x)), uintptr(uint32(pt.y))}
}

func shellDropPumpMessages() {
	var msg [8]uintptr // enough space for MSG on 32- and 64-bit Windows
	for call(syscallProc("user32.dll", "PeekMessageW"), addressOf(&msg), 0, 0, 0, 1) != 0 {
		call(syscallProc("user32.dll", "TranslateMessage"), addressOf(&msg))
		call(syscallProc("user32.dll", "DispatchMessageW"), addressOf(&msg))
	}
}

// Include integrity information in failures: low-integrity/restricted hosts can
// write their temporary files yet still be rejected by the desktop Shell.
func shellDropLogEnvironment(t *testing.T, root string) {
	t.Helper()
	var label [256]byte
	var needed uint32
	err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenIntegrityLevel, &label[0], uint32(len(label)), &needed)
	if err != nil {
		t.Logf("GOOS=%s GOARCH=%s root=%q; token integrity query: %v", runtime.GOOS, runtime.GOARCH, root, err)
		return
	}
	mandatory := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&label[0]))
	t.Logf("GOOS=%s GOARCH=%s root=%q token-integrity=%s (S-1-16-8192 is Medium, S-1-16-4096 is Low)", runtime.GOOS, runtime.GOARCH, root, mandatory.Label.Sid.String())
}
