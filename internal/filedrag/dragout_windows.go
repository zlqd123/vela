//go:build windows

package filedrag

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// Win32 and OLE constants.
const (
	cfHDrop         = 15 // CF_HDROP
	tymedHglobal    = 0x0001
	dvaspectContent = 0x0001
	datadirGet      = 0x0001

	mkLButton = 0x0001
	mkRButton = 0x0002
	mkMButton = 0x0010
)

// HRESULT values.
const (
	hrOK                = 0x00000000 // S_OK
	hrFalse             = 0x00000001 // S_FALSE
	hrNotImpl           = 0x80004001 // E_NOTIMPL
	hrNoInterface       = 0x80004002 // E_NOINTERFACE
	hrPointer           = 0x80004003 // E_POINTER
	hrInvalidArg        = 0x80070057 // E_INVALIDARG
	hrOutOfMemory       = 0x8007000E // E_OUTOFMEMORY
	hrAdviseUnsupported = 0x80040001 // OLE_E_ADVISENOTSUPPORTED
	hrFormatEtc         = 0x80040064 // DV_E_FORMATETC

	hrDrop              = 0x00040100 // DRAGDROP_S_DROP
	hrCancel            = 0x00040101 // DRAGDROP_S_CANCEL
	hrUseDefaultCursors = 0x00040102 // DRAGDROP_S_USEDEFAULTCURSORS
)

// allowedEffects is intentionally copy-only: a file drag must never move or
// link files out of Vela's local pane, and staged remote files are copies too.
const allowedEffects = EffectCopy

// guid is a Win32 GUID.
type guid struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

// oleIID builds the GUID of an interface OLE itself defines.
func oleIID(data1 uint32) guid {
	return guid{data1, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
}

var (
	iidIUnknown       = oleIID(0x00000000)
	iidIEnumFORMATETC = oleIID(0x00000103)
	iidIDataObject    = oleIID(0x0000010e)
	iidIDropSource    = oleIID(0x00000121)
)

// formatEtc mirrors Win32 FORMATETC.
type formatEtc struct {
	format uint16
	_      uint16
	target uintptr
	aspect uint32
	index  int32
	tyMed  uint32
}

// stgMedium mirrors the pointer-aligned Win32 STGMEDIUM layout.
type stgMedium struct {
	tyMed   uint32
	hGlobal uintptr
	pUnk    uintptr
}

var formatEtcSize = unsafe.Sizeof(formatEtc{})

// comObj heads every interface pointer handed to the system: COM finds
// the vtable through it and counts references on it. An object stays
// pinned for as long as a reference is out.
type comObj struct {
	vtbl *uintptr
	refs atomic.Int32
}

var (
	liveMu sync.Mutex
	live   = map[*comObj]*runtime.Pinner{} // objects the system may still point at
)

func objOf(this uintptr) *comObj { return (*comObj)(ptr(this)) }

// keep gives obj its first reference and pins anchor, the whole Go value
// obj is the head of, until that reference is given back.
func keep(obj *comObj, anchor any) {
	obj.refs.Store(1)
	pin := new(runtime.Pinner)
	pin.Pin(anchor)
	// IDataObject retains a Go slice header, which in turn points at a
	// Go slice backing array and string buffers. Pin those pointees as well
	// while COM may call back after DragOut has returned to the runtime.
	if data, ok := anchor.(*dataObject); ok {
		if len(data.files) > 0 {
			pin.Pin(unsafe.Pointer(unsafe.SliceData(data.files)))
			for _, file := range data.files {
				if p := unsafe.StringData(file); p != nil {
					pin.Pin(unsafe.Pointer(p))
				}
			}
		}
	}
	liveMu.Lock()
	live[obj] = pin
	liveMu.Unlock()
}

func objAddRef(this, _, _ uintptr) uintptr {
	return uintptr(uint32(objOf(this).refs.Add(1)))
}

func objRelease(this, _, _ uintptr) uintptr {
	obj := objOf(this)
	refs := obj.refs.Add(-1)
	if refs == 0 {
		liveMu.Lock()
		pin := live[obj]
		delete(live, obj)
		liveMu.Unlock()
		if pin != nil {
			pin.Unpin()
		}
	}
	return uintptr(uint32(refs))
}

// queryInterface answers IUnknown::QueryInterface for an object that
// implements exactly the interfaces listed besides IUnknown.
func queryInterface(this, riid, out uintptr, ifaces ...*guid) uintptr {
	if out == 0 {
		return hrPointer
	}
	slot := (*uintptr)(ptr(out))
	*slot = 0
	if riid == 0 {
		return hrInvalidArg
	}
	asked := (*guid)(ptr(riid))
	known := *asked == iidIUnknown
	for _, iface := range ifaces {
		known = known || *asked == *iface
	}
	if !known {
		return hrNoInterface
	}
	*slot = this
	objAddRef(this, 0, 0)
	return hrOK
}

func notImplemented(_, _, _ uintptr) uintptr { return hrNotImpl }

// --- IDataObject ---

// dataObject offers the dragged files as CF_HDROP, the file format every
// drop target accepts.
type dataObject struct {
	comObj
	files []string
}

var hdropFormat = formatEtc{format: cfHDrop, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}

// formats is what the data object can hand out, in enumeration order.
var formats = []formatEtc{hdropFormat}

// dropFilesGlobal builds the CF_HDROP payload: a DROPFILES header,
// then the file names as UTF-16, each name and the list itself ended
// by a NUL. The receiver frees it.
func dropFilesGlobal(files []string) uintptr {
	words := []uint16{20, 0, 0, 0, 0, 0, 0, 0, 1, 0} // pFiles = 20, fWide = TRUE
	for _, f := range files {
		words = append(words, utf16.Encode([]rune(f))...)
		words = append(words, 0)
	}
	words = append(words, 0)
	h := call(globalAlloc, gmemMoveable, uintptr(len(words)*2))
	if h == 0 {
		return 0
	}
	p := call(globalLock, h)
	if p == 0 {
		call(globalFree, h)
		return 0
	}
	copy((*[1 << 28]uint16)(ptr(p))[:len(words)], words)
	call(globalUnlock, h)
	return h
}

func dataQueryGetData(_, pFmt, _ uintptr) uintptr {
	if pFmt == 0 {
		return hrInvalidArg
	}
	f := (*formatEtc)(ptr(pFmt))
	if f.target == 0 && f.format == cfHDrop && f.aspect == dvaspectContent && f.index == -1 && f.tyMed&tymedHglobal != 0 {
		return hrOK
	}
	return hrFormatEtc
}

func dataGetData(this, pFmt, pMedium uintptr) uintptr {
	if pMedium == 0 {
		return hrPointer
	}
	medium := (*stgMedium)(ptr(pMedium))
	*medium = stgMedium{}
	if dataQueryGetData(this, pFmt, 0) != hrOK {
		return hrFormatEtc
	}
	h := dropFilesGlobal((*dataObject)(ptr(this)).files)
	if h == 0 {
		return hrOutOfMemory
	}
	*medium = stgMedium{tyMed: tymedHglobal, hGlobal: h}
	return hrOK
}

// enumFormats walks the data object's formats, as IEnumFORMATETC.
type enumFormats struct {
	comObj
	pos int
}

func dataEnumFormats(_, direction, out uintptr) uintptr {
	if out == 0 {
		return hrPointer
	}
	slot := (*uintptr)(ptr(out))
	*slot = 0
	if direction != datadirGet {
		return hrNotImpl
	}
	e := &enumFormats{vtbl: &enumFormatsVtbl[0]}
	keep(&e.comObj, e)
	*slot = uintptr(unsafe.Pointer(e))
	return hrOK
}

func enumNext(this, celt, rgelt, fetched uintptr) uintptr {
	e := (*enumFormats)(ptr(this))
	if celt > 0 && rgelt == 0 || celt > 1 && fetched == 0 {
		return hrPointer
	}
	n := uintptr(0)
	for e.pos < len(formats) && n < celt {
		*(*formatEtc)(ptr(rgelt + n*formatEtcSize)) = formats[e.pos]
		e.pos++
		n++
	}
	if fetched != 0 {
		*(*uint32)(ptr(fetched)) = uint32(n)
	}
	if n != celt {
		return hrFalse
	}
	return hrOK
}

func enumSkip(this, celt, _, _ uintptr) uintptr {
	e := (*enumFormats)(ptr(this))
	for e.pos < len(formats) && celt > 0 {
		e.pos++
		celt--
	}
	if celt != 0 {
		return hrFalse
	}
	return hrOK
}

func enumReset(this, _, _, _ uintptr) uintptr {
	(*enumFormats)(ptr(this)).pos = 0
	return hrOK
}

// --- IDropSource ---

// dropSource lets a drag end when the button is released or Escape is
// pressed, and leaves the cursors to the system.
type dropSource struct {
	comObj
}

func dropQueryContinueDrag(_, escape, keys uintptr) uintptr {
	if escape != 0 {
		return hrCancel
	}
	if keys&(mkLButton|mkRButton|mkMButton) == 0 {
		return hrDrop
	}
	return hrOK
}

func dropGiveFeedback(_, _ uintptr) uintptr { return hrUseDefaultCursors }

// adviseUnsupported answers DAdvise: nobody is told of data changes.
func adviseUnsupported(_, _, _, _, _ uintptr) uintptr { return hrAdviseUnsupported }

// dataSetData answers SetData, by which a drop target reports what it
// did with the data. The report is of no use here, but a medium handed
// over has to be freed.
func dataSetData(_, _, pMedium, release uintptr) uintptr {
	if pMedium == 0 {
		return hrPointer
	}
	medium := (*stgMedium)(ptr(pMedium))
	if release != 0 {
		switch {
		case medium.pUnk != 0:
			comRelease(medium.pUnk)
		case medium.tyMed == tymedHglobal && medium.hGlobal != 0:
			call(globalFree, medium.hGlobal)
		}
		*medium = stgMedium{}
	}
	return hrOK
}

// comRelease lets go of a reference to any COM object, ours or not.
func comRelease(obj uintptr) {
	vtbl := *(*uintptr)(ptr(obj))
	release := *(*uintptr)(ptr(vtbl + 2*unsafe.Sizeof(uintptr(0))))
	call2(release, obj)
}

// call2 invokes a function pointer, which is what a COM method is.
func call2(fn, arg uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, arg)
	return r
}

// Slots of the IDataObject methods, for callers invoking them the way
// the system does.
const (
	slotGetData       = 3
	slotQueryGetData  = 5
	slotSetData       = 7
	slotEnumFormatEtc = 8
)

// The vtables. COM calls a method through the slot at its index, which
// is its place in the interface definition.
var (
	// IDataObject. SetData sits between GetCanonicalFormatEtc and
	// EnumFormatEtc and is easy to miss: it is absent from the method
	// list most documentation shows.
	dataObjectVtbl = []uintptr{
		syscall.NewCallback(func(this, a, b uintptr) uintptr { return queryInterface(this, a, b, &iidIDataObject) }),
		syscall.NewCallback(objAddRef),
		syscall.NewCallback(objRelease),
		syscall.NewCallback(dataGetData),
		syscall.NewCallback(notImplemented), // GetDataHere
		syscall.NewCallback(dataQueryGetData),
		syscall.NewCallback(notImplemented), // GetCanonicalFormatEtc
		syscall.NewCallback(dataSetData),
		syscall.NewCallback(dataEnumFormats),
		syscall.NewCallback(adviseUnsupported), // DAdvise
		syscall.NewCallback(notImplemented),    // DUnadvise
		syscall.NewCallback(notImplemented),    // EnumDAdvise
	}
	enumFormatsVtbl = []uintptr{
		syscall.NewCallback(func(this, a, b uintptr) uintptr { return queryInterface(this, a, b, &iidIEnumFORMATETC) }),
		syscall.NewCallback(objAddRef),
		syscall.NewCallback(objRelease),
		syscall.NewCallback(enumNext),       // Next
		syscall.NewCallback(enumSkip),       // Skip
		syscall.NewCallback(enumReset),      // Reset
		syscall.NewCallback(notImplemented), // Clone
	}
	dropSourceVtbl = []uintptr{
		syscall.NewCallback(func(this, a, b uintptr) uintptr { return queryInterface(this, a, b, &iidIDropSource) }),
		syscall.NewCallback(objAddRef),
		syscall.NewCallback(objRelease),
		syscall.NewCallback(dropQueryContinueDrag), // QueryContinueDrag
		syscall.NewCallback(dropGiveFeedback),      // GiveFeedback
	}
)

// DragOut starts a system drag of files and blocks until the user drops
// them on another program or cancels. Call it on the thread that owns
// the window the drag started in, while the mouse button is still held.
func DragOut(files []string) (Effect, error) {
	if len(files) == 0 {
		return EffectNone, errors.New("filedrag: nothing to drag")
	}
	ownedFiles := make([]string, len(files))
	for i, file := range files {
		if file == "" {
			return EffectNone, errors.New("filedrag: empty path")
		}
		ownedFiles[i] = strings.Clone(file)
	}
	// OLE drag and drop needs the calling thread as a single-threaded
	// apartment; S_FALSE means it already was one.
	hr := uint32(call(oleInitialize, 0))
	if hr != hrOK && hr != hrFalse {
		return EffectNone, fmt.Errorf("filedrag: OleInitialize: hresult 0x%08x", hr)
	}
	defer call(oleUninitialize)
	data := &dataObject{files: ownedFiles, comObj: comObj{vtbl: &dataObjectVtbl[0]}}
	keep(&data.comObj, data)
	source := &dropSource{comObj: comObj{vtbl: &dropSourceVtbl[0]}}
	keep(&source.comObj, source)

	effect := uintptr(allowedEffects)
	hr = uint32(call(doDragDrop,
		uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(source)),
		effect, uintptr(unsafe.Pointer(&effect)),
	))
	objRelease(uintptr(unsafe.Pointer(data)), 0, 0)
	objRelease(uintptr(unsafe.Pointer(source)), 0, 0)
	switch hr {
	case hrOK, hrDrop:
		return Effect(lo32(effect)) & allowedEffects, nil
	case hrCancel:
		return EffectNone, nil
	}
	return EffectNone, fmt.Errorf("filedrag: DoDragDrop: hresult 0x%08x", hr)
}
