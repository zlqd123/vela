//go:build windows

package filedrag

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

// hdropWords is the CF_HDROP payload of files dropped at pt.
func hdropWords(files []string, pt point) []uint16 {
	words := []uint16{20, 0, uint16(pt.x), uint16(pt.x >> 16), uint16(pt.y), uint16(pt.y >> 16), 0, 0, 1, 0}
	for _, f := range files {
		words = append(words, utf16.Encode([]rune(f))...)
		words = append(words, 0)
	}
	return append(words, 0)
}

// globalWords copies words into a movable global block.
func globalWords(t *testing.T, words []uint16) uintptr {
	t.Helper()
	h := call(globalAlloc, gmemMoveable, uintptr(len(words)*2))
	if h == 0 {
		t.Fatal("GlobalAlloc failed")
	}
	p := call(globalLock, h)
	if p == 0 {
		call(globalFree, h)
		t.Fatal("GlobalLock failed")
	}
	copy((*[1 << 28]uint16)(ptr(p))[:len(words)], words)
	call(globalUnlock, h)
	return h
}

// readHDROP decodes the DROPFILES payload words holds.
func readHDROP(words []uint16) (files []string) {
	for i := int(words[0]) / 2; i < len(words) && words[i] != 0; {
		j := i
		for j < len(words) && words[j] != 0 {
			j++
		}
		files = append(files, string(utf16.Decode(words[i:j])))
		i = j + 1
	}
	return files
}

// vmethod calls the COM method at index i of the interface obj is.
func vmethod(obj uintptr, i int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptr(obj))
	fn := *(*uintptr)(ptr(vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func addressOf[T any](v *T) uintptr { return uintptr(unsafe.Pointer(v)) }

func liveObjects() int {
	liveMu.Lock()
	defer liveMu.Unlock()
	return len(live)
}

func TestDropPathsReadsTheDroppedFiles(t *testing.T) {
	files := []string{`C:\Users\张三\report.txt`, `D:\data\a b\日志.log`}
	// dropPaths releases the handle itself, so none is registered for cleanup.
	paths, x, y := dropPaths(0, globalWords(t, hdropWords(files, point{600, 300})))
	if !slices.Equal(paths, files) {
		t.Fatalf("dropPaths = %q, want %q", paths, files)
	}
	if x != 600 || y != 300 {
		t.Fatalf("drop point = %v, %v; want 600, 300", x, y)
	}
}

func TestDropPathsSurvivesAnEmptyDrop(t *testing.T) {
	paths, _, _ := dropPaths(0, globalWords(t, hdropWords(nil, point{})))
	if len(paths) != 0 {
		t.Fatalf("dropPaths = %q, want none", paths)
	}
}

func TestDataObjectHandsOutTheFilesAsHDROP(t *testing.T) {
	files := []string{`C:\one.txt`, `D:\dir\二.bin`}
	data := &dataObject{files: files, comObj: comObj{vtbl: &dataObjectVtbl[0]}}
	keep(&data.comObj, data)
	this := addressOf(data)
	defer objRelease(this, 0, 0)

	var out uintptr
	if hr := vmethod(this, 0, addressOf(&iidIDataObject), addressOf(&out)); hr != hrOK || out != this {
		t.Fatalf("QueryInterface(IID_IDataObject) = %#x, %#x", hr, out)
	}
	objRelease(out, 0, 0)
	unknown := guid{0xDEADBEEF, 0x1234, 0x5678, [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}
	if hr := vmethod(this, 0, addressOf(&unknown), addressOf(&out)); hr != hrNoInterface || out != 0 {
		t.Fatalf("QueryInterface(unknown) = %#x, %#x", hr, out)
	}

	want := formatEtc{format: cfHDrop, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
	if hr := vmethod(this, slotQueryGetData, addressOf(&want)); hr != hrOK {
		t.Fatalf("QueryGetData(CF_HDROP) = %#x", hr)
	}
	text := formatEtc{format: 1 /* CF_TEXT */, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
	if hr := vmethod(this, slotQueryGetData, addressOf(&text)); hr != hrFormatEtc {
		t.Fatalf("QueryGetData(CF_TEXT) = %#x", hr)
	}

	var medium stgMedium
	if hr := vmethod(this, slotGetData, addressOf(&want), addressOf(&medium)); hr != hrOK {
		t.Fatalf("GetData = %#x", hr)
	}
	if medium.tyMed != tymedHglobal || medium.hGlobal == 0 || medium.pUnk != 0 {
		t.Fatalf("STGMEDIUM = %+v", medium)
	}
	p := call(globalLock, medium.hGlobal)
	if p == 0 {
		t.Fatal("GlobalLock failed on the medium")
	}
	got := readHDROP((*[1 << 28]uint16)(ptr(p))[:len(hdropWords(files, point{}))])
	call(globalUnlock, medium.hGlobal)
	call(globalFree, medium.hGlobal) // what ReleaseStgMedium does for the receiver
	if !slices.Equal(got, files) {
		t.Fatalf("CF_HDROP lists %q, want %q", got, files)
	}
	// A format the object lacks leaves an empty medium, not a stale one.
	if hr := vmethod(this, slotGetData, addressOf(&text), addressOf(&medium)); hr != hrFormatEtc || medium != (stgMedium{}) {
		t.Fatalf("GetData(CF_TEXT) = %#x, medium %+v", hr, medium)
	}
}

func TestDataObjectEnumeratesItsFormats(t *testing.T) {
	data := &dataObject{comObj: comObj{vtbl: &dataObjectVtbl[0]}}
	keep(&data.comObj, data)
	this := addressOf(data)
	defer objRelease(this, 0, 0)

	var enum, queryOut uintptr
	if hr := vmethod(this, slotEnumFormatEtc, datadirGet, addressOf(&enum)); hr != hrOK || enum == 0 {
		t.Fatalf("EnumFormatEtc(DATADIR_GET) = %#x, %#x", hr, enum)
	}
	defer objRelease(enum, 0, 0)
	if hr := vmethod(enum, 0, addressOf(&iidIEnumFORMATETC), addressOf(&queryOut)); hr != hrOK {
		t.Fatalf("the enumerator is not an IEnumFORMATETC: %#x", hr)
	}
	objRelease(queryOut, 0, 0)

	var f formatEtc
	var fetched uint32
	if hr := vmethod(enum, 3, 1, addressOf(&f), addressOf(&fetched)); hr != hrOK || fetched != 1 || f != hdropFormat {
		t.Fatalf("Next = %#x, fetched %d, format %+v", hr, fetched, f)
	}
	if hr := vmethod(enum, 3, 1, addressOf(&f), addressOf(&fetched)); hr != hrFalse || fetched != 0 {
		t.Fatalf("Next past the end = %#x, fetched %d", hr, fetched)
	}
	if hr := vmethod(enum, 5); hr != hrOK {
		t.Fatalf("Reset = %#x", hr)
	}
	if hr := vmethod(enum, 4, 1); hr != hrOK {
		t.Fatalf("Skip = %#x", hr)
	}
	if hr := vmethod(enum, 4, 1); hr != hrFalse {
		t.Fatalf("Skip past the end = %#x", hr)
	}
}

func TestDropSourceEndsTheDrag(t *testing.T) {
	source := &dropSource{comObj: comObj{vtbl: &dropSourceVtbl[0]}}
	keep(&source.comObj, source)
	this := addressOf(source)
	defer objRelease(this, 0, 0)
	for _, tc := range []struct {
		escape, keys uintptr
		want         uintptr
	}{
		{0, mkLButton, hrOK},
		{0, mkRButton | mkLButton, hrOK},
		{0, 0, hrDrop},
		{1, mkLButton, hrCancel},
	} {
		if hr := vmethod(this, 3, tc.escape, tc.keys); hr != tc.want {
			t.Errorf("QueryContinueDrag(escape=%d, keys=%#x) = %#x, want %#x", tc.escape, tc.keys, hr, tc.want)
		}
	}
	if hr := vmethod(this, 4, uintptr(EffectCopy)); hr != hrUseDefaultCursors {
		t.Errorf("GiveFeedback = %#x", hr)
	}
}

func TestObjectLivesWhileAReferenceIsOut(t *testing.T) {
	data := &dataObject{comObj: comObj{vtbl: &dataObjectVtbl[0]}}
	keep(&data.comObj, data)
	this := addressOf(data)
	objAddRef(this, 0, 0)
	objRelease(this, 0, 0)
	if liveObjects() != 1 {
		t.Fatal("the object was forgotten while a reference was still out")
	}
	objRelease(this, 0, 0)
	if liveObjects() != 0 {
		t.Fatal("the object outlived its last reference")
	}
}

// The interface IDs, the vtable slots and the FORMATETC layout are
// written out by hand, so check them against data objects the system
// itself implements: OLE's view of the clipboard. These objects are not
// ours, so they are released through their own vtable.
func TestInterfaceMatchesTheSystem(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr := uint32(call(oleInitialize, 0)); hr != hrOK && hr != hrFalse {
		t.Skipf("OleInitialize: hresult 0x%08x", hr)
	}
	defer call(syscallProc("ole32.dll", "OleUninitialize"), 0)

	var data uintptr
	if hr := uint32(call(syscallProc("ole32.dll", "OleGetClipboard"), addressOf(&data))); hr != hrOK || data == 0 {
		t.Skipf("the clipboard offers no data object: hresult 0x%08x", hr)
	}
	defer vmethod(data, 2)

	var out uintptr
	if hr := vmethod(data, 0, addressOf(&iidIDataObject), addressOf(&out)); hr != hrOK {
		t.Fatalf("the system's data object does not know IID_IDataObject as written here: %#x", hr)
	}
	vmethod(out, 2)

	// EnumFormatEtc is slot 6: with the slots shifted, this handed the
	// direction to GetCanonicalFormatEtc, which read it as a pointer.
	var enum uintptr
	if hr := vmethod(data, slotEnumFormatEtc, datadirGet, addressOf(&enum)); hr != hrOK || enum == 0 {
		t.Skipf("the clipboard data object enumerates no formats: %#x", hr)
	}
	defer vmethod(enum, 2)
	if hr := vmethod(enum, 0, addressOf(&iidIEnumFORMATETC), addressOf(&out)); hr != hrOK {
		t.Fatalf("the system's enumerator does not know IID_IEnumFORMATETC as written here: %#x", hr)
	}
	vmethod(out, 2)

	// Next hands back the first format in a FORMATETC laid out like ours.
	var first formatEtc
	var fetched uint32
	hr := vmethod(enum, 3, 1, addressOf(&first), addressOf(&fetched))
	if hr != hrOK && hr != hrFalse {
		t.Fatalf("the system's IEnumFORMATETC::Next = %#x", hr)
	}
	if hr == hrFalse || fetched != 1 {
		t.Skip("the clipboard is empty")
	}
	// QueryGetData is slot 10, and the system's own format passes.
	if hr := vmethod(data, slotQueryGetData, addressOf(&first)); hr != hrOK {
		t.Fatalf("the system's QueryGetData on its own format = %#x, format %+v", hr, first)
	}
}

// TestDragOutLive exercises the real OLE modal loop. Cancel on its owning
// thread instead of injecting input into the user's foreground application.
//
//	VELA_FILEDRAG_LIVE=1 go test ./internal/filedrag -run TestDragOutLive
func TestDragOutLive(t *testing.T) {
	if os.Getenv("VELA_FILEDRAG_LIVE") == "" {
		t.Skip("set VELA_FILEDRAG_LIVE=1 to start a real system drag")
	}
	file := t.TempDir() + `\drag-probe.txt`
	if err := os.WriteFile(file, []byte("Vela drag probe"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	thread := make(chan uintptr, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var msg [8]uintptr // large enough for the Win32 MSG structure
		call(syscallProc("user32.dll", "PeekMessageW"), addressOf(&msg), 0, 0, 0, 0)
		thread <- call(syscallProc("kernel32.dll", "GetCurrentThreadId"))
		_, err := DragOut([]string{file})
		done <- err
	}()
	id := <-thread
	time.Sleep(500 * time.Millisecond)
	if posted := call(syscallProc("user32.dll", "PostThreadMessageW"), id, 0x0100, 0x1b, 0); posted == 0 {
		t.Fatal("could not post Escape to the drag thread")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DragOut: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("OLE drag did not cancel on its owning thread")
	}
	if n := liveObjects(); n != 0 {
		t.Fatalf("live = %d after the drag", n)
	}
}

func syscallProc(dll, name string) *syscall.LazyProc {
	return syscall.NewLazyDLL(dll).NewProc(name)
}

func TestStageDir(t *testing.T) {
	dir, err := StageDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dir, stagePrefix) {
		t.Fatalf("StageDir = %q", dir)
	}
	DiscardStaged(dir, 0)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the staging dir outlived DiscardStaged")
	}
}
