//go:build windows

package filedrag

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	cbOleGet         = ole32.NewProc("OleGetClipboard")
	cbOleSet         = ole32.NewProc("OleSetClipboard")
	cbOleFlush       = ole32.NewProc("OleFlushClipboard")
	cbOleCurrent     = ole32.NewProc("OleIsCurrentClipboard")
	cbReleaseMedium  = ole32.NewProc("ReleaseStgMedium")
	cbRegisterFormat = user32.NewProc("RegisterClipboardFormatW")
	cbSequence       = user32.NewProc("GetClipboardSequenceNumber")
	cbPeek           = user32.NewProc("PeekMessageW")
	cbTranslate      = user32.NewProc("TranslateMessage")
	cbDispatch       = user32.NewProc("DispatchMessageW")
	cbWait           = user32.NewProc("MsgWaitForMultipleObjectsEx")
	cbGlobalSize     = kernel32.NewProc("GlobalSize")
	cbDecodeANSI     = kernel32.NewProc("MultiByteToWideChar")
)

type clipboardRequest struct {
	fn     func() (ClipboardSnapshot, error)
	result chan clipboardResult
}
type clipboardResult struct {
	snapshot ClipboardSnapshot
	err      error
}

// nativeFileClipboard owns its apartment, COM roots and wake event. Nothing in
// the GUI toolkit or another COM apartment is used as the clipboard owner.
type nativeFileClipboard struct {
	mu                                              sync.Mutex
	closed                                          bool
	requests                                        chan clipboardRequest
	event                                           windows.Handle
	done                                            chan struct{}
	objectsMu                                       sync.Mutex
	objects                                         map[*clipboardCOM]any
	current                                         *clipboardData
	closing                                         bool // apartment only
	preferred, performed, logical, succeeded, token uint16
}

// NewFileClipboard starts a dedicated, pumped OLE single-threaded apartment.
func NewFileClipboard() (FileClipboard, error) {
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("filedrag: clipboard event: %w", err)
	}
	c := &nativeFileClipboard{event: event, requests: make(chan clipboardRequest, 32), done: make(chan struct{}), objects: make(map[*clipboardCOM]any)}
	ready := make(chan error, 1)
	go c.run(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return c, nil
}

func (c *nativeFileClipboard) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)
	defer func() { _ = windows.CloseHandle(c.event) }()
	hr := uint32(clipboardCall(oleInitialize, 0))
	if hr != hrOK && hr != hrFalse {
		ready <- clipboardHR("OleInitialize", hr)
		return
	}
	defer clipboardCall(oleUninitialize)
	formats := []*uint16{&c.preferred, &c.performed, &c.logical, &c.succeeded, &c.token}
	for i, name := range []string{"Preferred DropEffect", "Performed DropEffect", "Logical Performed DropEffect", "Paste Succeeded", "Vela.FileClipboard.Owner.v1"} {
		text, _ := syscall.UTF16FromString(name)
		*formats[i] = uint16(clipboardCall(cbRegisterFormat, uintptr(unsafe.Pointer(&text[0]))))
		if *formats[i] == 0 {
			ready <- errors.New("filedrag: register clipboard format failed")
			return
		}
	}
	ready <- nil
	for {
		for {
			select {
			case req := <-c.requests:
				snapshot, err := req.fn()
				req.result <- clipboardResult{snapshot, err}
			default:
				goto pumped
			}
		}
	pumped:
		var msg [8]uintptr
		for clipboardCall(cbPeek, uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1) != 0 {
			clipboardCall(cbTranslate, uintptr(unsafe.Pointer(&msg)))
			clipboardCall(cbDispatch, uintptr(unsafe.Pointer(&msg)))
		}
		c.objectsMu.Lock()
		empty := len(c.objects) == 0
		c.objectsMu.Unlock()
		if c.closing && empty {
			return
		}
		handle := c.event
		clipboardCall(cbWait, 1, uintptr(unsafe.Pointer(&handle)), 100, 0x04ff, 4)
	}
}

func (c *nativeFileClipboard) invoke(fn func() (ClipboardSnapshot, error)) (ClipboardSnapshot, error) {
	result := make(chan clipboardResult, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ClipboardSnapshot{}, ErrClipboardClosed
	}
	c.requests <- clipboardRequest{fn, result}
	_ = windows.SetEvent(c.event)
	c.mu.Unlock()
	r := <-result
	return r.snapshot, r.err
}

func clipboardHR(operation string, hr uint32) error {
	return fmt.Errorf("filedrag: %s: HRESULT %#08x", operation, hr)
}

//go:uintptrescapes
func clipboardCall(proc *syscall.LazyProc, args ...uintptr) uintptr {
	r, _, _ := proc.Call(args...)
	return r
}

//go:uintptrescapes
func clipboardCOMCall(obj uintptr, slot uintptr, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptr(obj))
	fn := *(*uintptr)(ptr(vtbl + slot*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func (c *nativeFileClipboard) Read() (ClipboardSnapshot, error) {
	return c.invoke(func() (ClipboardSnapshot, error) {
		snap, obj, err := c.read()
		if obj != 0 {
			comRelease(obj)
		}
		return snap, err
	})
}

// read retains the IDataObject for Complete so the acknowledged object is
// exactly the object whose generation and bounded formats were inspected.
func (c *nativeFileClipboard) read() (ClipboardSnapshot, uintptr, error) {
	for attempt := 0; attempt < 6; attempt++ {
		before := uint32(clipboardCall(cbSequence))
		var obj uintptr
		hr := uint32(clipboardCall(cbOleGet, uintptr(unsafe.Pointer(&obj))))
		if hr != hrOK {
			// Clipboard listeners (including Explorer) can briefly hold the
			// clipboard just after publication. Retry only this transient error;
			// each attempt still verifies a single clipboard generation below.
			if hr == 0x800401d0 && attempt < 5 { // CLIPBRD_E_CANT_OPEN
				time.Sleep(20 * time.Millisecond)
				continue
			}
			return ClipboardSnapshot{}, 0, clipboardHR("OleGetClipboard", hr)
		}
		if obj == 0 {
			return ClipboardSnapshot{Sequence: before}, 0, nil
		}
		snap := ClipboardSnapshot{}
		data, found, err := clipboardGetBytes(obj, cfHDrop, clipboardMaxBytes)
		if err == nil && found {
			snap.Paths, err = parseClipboardDropFiles(data, clipboardANSI)
		}
		if err == nil && len(snap.Paths) > 0 {
			var effect []byte
			effect, _, err = clipboardGetBytes(obj, c.preferred, 4)
			if len(effect) == 4 {
				snap.Move = Effect(binary.LittleEndian.Uint32(effect)) == EffectMove
			}
			if err == nil {
				var token []byte
				token, _, err = clipboardGetBytes(obj, c.token, clipboardMaxToken+1)
				if end := strings.IndexByte(string(token), 0); end >= 0 && end <= clipboardMaxToken {
					snap.Token = string(token[:end])
				}
			}
		}
		snap.Sequence = uint32(clipboardCall(cbSequence))
		if err != nil {
			comRelease(obj)
			return ClipboardSnapshot{}, 0, err
		}
		if snap.Sequence == before {
			return snap, obj, nil
		}
		comRelease(obj)
	}
	return ClipboardSnapshot{}, 0, ErrClipboardChanged
}

func clipboardGetBytes(obj uintptr, format uint16, limit int) ([]byte, bool, error) {
	f := formatEtc{format: format, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
	if uint32(clipboardCOMCall(obj, slotQueryGetData, uintptr(unsafe.Pointer(&f)))) != hrOK {
		return nil, false, nil
	}
	var medium stgMedium
	hr := uint32(clipboardCOMCall(obj, slotGetData, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&medium))))
	if hr != hrOK {
		return nil, false, clipboardHR("IDataObject.GetData", hr)
	}
	defer clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&medium)))
	if medium.tyMed != tymedHglobal || medium.hGlobal == 0 {
		return nil, false, errors.New("filedrag: clipboard medium is not HGLOBAL")
	}
	n := clipboardCall(cbGlobalSize, medium.hGlobal)
	// HGLOBAL allocations may be rounded above the requested DWORD size.
	if limit == 4 {
		if n < 4 || n > 64 {
			return nil, false, errors.New("filedrag: invalid clipboard effect size")
		}
	} else if n == 0 || n > uintptr(limit+16) {
		return nil, false, errors.New("filedrag: clipboard format exceeds size limit")
	}
	if limit == 4 {
		n = 4
	}
	p := clipboardCall(globalLock, medium.hGlobal)
	if p == 0 {
		return nil, false, errors.New("filedrag: clipboard GlobalLock failed")
	}
	data := append([]byte(nil), unsafe.Slice((*byte)(ptr(p)), int(n))...)
	clipboardCall(globalUnlock, medium.hGlobal)
	return data, true, nil
}

func clipboardANSI(data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	n := clipboardCall(cbDecodeANSI, 0, 0, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, 0)
	if n == 0 || n > clipboardMaxBytes {
		return "", errors.New("filedrag: invalid ANSI path")
	}
	words := make([]uint16, n)
	if clipboardCall(cbDecodeANSI, 0, 0, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&words[0])), n) != n {
		return "", errors.New("filedrag: ANSI conversion failed")
	}
	return syscall.UTF16ToString(words), nil
}

func (c *nativeFileClipboard) Publish(input ClipboardOffer) (ClipboardSnapshot, error) {
	offer, err := cloneClipboardOffer(input)
	if err != nil {
		return ClipboardSnapshot{}, err
	}
	return c.invoke(func() (ClipboardSnapshot, error) {
		if offer.ExpectedSequence != nil && uint32(clipboardCall(cbSequence)) != *offer.ExpectedSequence {
			return ClipboardSnapshot{}, ErrClipboardChanged
		}
		d := &clipboardData{offer: offer, callbacks: clipboardCallbacks{move: offer.Move, onMove: offer.OnMove, onRelease: offer.OnRelease}}
		d.vtbl = &clipboardDataVtbl[0]
		c.root(&d.clipboardCOM, d)
		d.owner = c
		// Check again immediately before OLE replacement (allocation above can
		// allow a background external clipboard owner to advance the sequence).
		if offer.ExpectedSequence != nil && uint32(clipboardCall(cbSequence)) != *offer.ExpectedSequence {
			clipboardRelease(uintptr(unsafe.Pointer(d)))
			return ClipboardSnapshot{}, ErrClipboardChanged
		}
		hr := uint32(clipboardCall(cbOleSet, uintptr(unsafe.Pointer(d))))
		if hr == hrOK {
			c.current = d
		}
		clipboardRelease(uintptr(unsafe.Pointer(d)))
		if hr != hrOK {
			return ClipboardSnapshot{}, clipboardHR("OleSetClipboard", hr)
		}
		return ClipboardSnapshot{Paths: append([]string(nil), offer.Paths...), Move: offer.Move, Token: offer.Token, Sequence: uint32(clipboardCall(cbSequence))}, nil
	})
}

func (c *nativeFileClipboard) Clear(expected ClipboardSnapshot) error {
	_, err := c.invoke(func() (ClipboardSnapshot, error) { return ClipboardSnapshot{}, c.clear(expected) })
	return err
}
func (c *nativeFileClipboard) clear(expected ClipboardSnapshot) error {
	current, obj, err := c.read()
	if obj != 0 {
		defer comRelease(obj)
	}
	if err != nil {
		return err
	}
	if !sameClipboard(expected, current) {
		return ErrClipboardChanged
	}
	if uint32(clipboardCall(cbSequence)) != expected.Sequence {
		return ErrClipboardChanged
	}
	if hr := uint32(clipboardCall(cbOleSet, 0)); hr != hrOK {
		return clipboardHR("OleSetClipboard(clear)", hr)
	}
	return nil
}

func (c *nativeFileClipboard) Complete(expected ClipboardSnapshot, effect Effect) error {
	_, err := c.invoke(func() (ClipboardSnapshot, error) {
		current, obj, err := c.read()
		if obj != 0 {
			defer comRelease(obj)
		}
		if err != nil {
			return ClipboardSnapshot{}, err
		}
		if !sameClipboard(expected, current) || uint32(clipboardCall(cbSequence)) != expected.Sequence {
			return ClipboardSnapshot{}, ErrClipboardChanged
		}
		if effect != EffectMove || !expected.Move || len(expected.Paths) == 0 {
			return ClipboardSnapshot{}, nil
		}
		if obj == 0 {
			return ClipboardSnapshot{}, nil
		}
		// Shell optimized moves report their real operation via these formats.
		// Every SetData has the four-argument ABI including fRelease.
		for _, format := range []uint16{c.performed, c.logical, c.succeeded} {
			if uint32(clipboardCall(cbSequence)) != expected.Sequence {
				return ClipboardSnapshot{}, ErrClipboardChanged
			}
			if err := clipboardSetEffect(obj, format, effect); err != nil {
				return ClipboardSnapshot{}, err
			}
		}
		return ClipboardSnapshot{}, c.clear(expected)
	})
	return err
}

func clipboardSetEffect(obj uintptr, format uint16, effect Effect) error {
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, uint32(effect))
	h := clipboardBytesGlobal(data)
	if h == 0 {
		return errors.New("filedrag: allocate effect medium")
	}
	medium := stgMedium{tyMed: tymedHglobal, hGlobal: h}
	f := formatEtc{format: format, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
	hr := uint32(clipboardCOMCall(obj, slotSetData, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&medium)), 1))
	if hr != hrOK {
		clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&medium)))
		return clipboardHR("IDataObject.SetData", hr)
	}
	return nil
}

// Close persists ordinary local offers, but clears offers with cleanup callbacks:
// flushing a staging path would leave a dangling CF_HDROP after cleanup. Existing
// consumers keep this apartment alive until their final Release; Close does not
// interrupt their transfer or wait indefinitely for another process.
func (c *nativeFileClipboard) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	result := make(chan clipboardResult, 1)
	c.requests <- clipboardRequest{result: result, fn: func() (ClipboardSnapshot, error) {
		var err error
		if d := c.current; d != nil && uint32(clipboardCall(cbOleCurrent, uintptr(unsafe.Pointer(d)))) == hrOK {
			p := cbOleFlush
			if d.offer.OnRelease != nil {
				p = cbOleSet
			}
			if hr := uint32(clipboardCall(p, 0)); hr != hrOK {
				err = clipboardHR("close clipboard", hr)
			}
		}
		c.closing = true
		return ClipboardSnapshot{}, err
	}}
	_ = windows.SetEvent(c.event)
	c.mu.Unlock()
	r := <-result
	return r.err
}

// COM headers and live roots are per clipboard owner. Vtables contain only
// immutable callback entrypoints, and no application clipboard business state.
type clipboardCOM struct {
	vtbl  *uintptr
	refs  atomic.Int32
	owner *nativeFileClipboard
	pin   runtime.Pinner
}

func (c *nativeFileClipboard) root(base *clipboardCOM, anchor any) {
	base.owner = c
	base.refs.Store(1)
	base.pin.Pin(anchor)
	base.pin.Pin(c)
	if d, ok := anchor.(*clipboardData); ok {
		if len(d.offer.Paths) > 0 {
			base.pin.Pin(unsafe.SliceData(d.offer.Paths))
		}
		for _, path := range d.offer.Paths {
			if p := unsafe.StringData(path); p != nil {
				base.pin.Pin(p)
			}
		}
		if p := unsafe.StringData(d.offer.Token); p != nil {
			base.pin.Pin(p)
		}
	}
	c.objectsMu.Lock()
	c.objects[base] = anchor
	c.objectsMu.Unlock()
}
func clipboardAddRef(this uintptr) uintptr {
	return uintptr(uint32((*clipboardCOM)(ptr(this)).refs.Add(1)))
}
func clipboardRelease(this uintptr) uintptr {
	base := (*clipboardCOM)(ptr(this))
	refs := base.refs.Add(-1)
	if refs == 0 {
		c := base.owner
		c.objectsMu.Lock()
		anchor := c.objects[base]
		delete(c.objects, base)
		c.objectsMu.Unlock()
		switch value := anchor.(type) {
		case *clipboardData:
			if c.current == value {
				c.current = nil
			}
			value.callbacks.release()
		case *clipboardMedium:
			clipboardCall(globalFree, value.h)
			clipboardRelease(uintptr(unsafe.Pointer(value.source)))
		}
		base.pin.Unpin()
		_ = windows.SetEvent(c.event)
	}
	return uintptr(uint32(refs))
}
func clipboardQI(this, riid, out uintptr, iface guid) uintptr {
	if out == 0 {
		return hrPointer
	}
	*(*uintptr)(ptr(out)) = 0
	if riid == 0 {
		return hrInvalidArg
	}
	asked := *(*guid)(ptr(riid))
	if asked != iidIUnknown && asked != iface {
		return hrNoInterface
	}
	*(*uintptr)(ptr(out)) = this
	clipboardAddRef(this)
	return hrOK
}

type clipboardMedium struct {
	clipboardCOM
	h      uintptr
	source *clipboardData
}

var clipboardMediumVtbl = []uintptr{
	syscall.NewCallback(func(this, a, b uintptr) uintptr { return clipboardQI(this, a, b, iidIUnknown) }),
	syscall.NewCallback(clipboardAddRef), syscall.NewCallback(clipboardRelease),
}

type clipboardData struct {
	clipboardCOM
	offer     ClipboardOffer
	callbacks clipboardCallbacks
}

func (d *clipboardData) formats() []formatEtc {
	return []formatEtc{hdropFormat, {format: d.owner.preferred, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}, {format: d.owner.token, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}}
}
func clipboardQueryData(this, pFmt uintptr) uintptr {
	if pFmt == 0 {
		return hrPointer
	}
	f := (*formatEtc)(ptr(pFmt))
	d := (*clipboardData)(ptr(this))
	if f.target != 0 || f.aspect != dvaspectContent || f.index != -1 || f.tyMed&tymedHglobal == 0 {
		return hrFormatEtc
	}
	for _, offered := range d.formats() {
		if f.format == offered.format {
			return hrOK
		}
	}
	return hrFormatEtc
}
func clipboardGetData(this, pFmt, pMedium uintptr) uintptr {
	if pMedium == 0 {
		return hrPointer
	}
	medium := (*stgMedium)(ptr(pMedium))
	*medium = stgMedium{}
	if clipboardQueryData(this, pFmt) != hrOK {
		return hrFormatEtc
	}
	d := (*clipboardData)(ptr(this))
	format := (*formatEtc)(ptr(pFmt)).format
	var h uintptr
	switch format {
	case cfHDrop:
		h = dropFilesGlobal(d.offer.Paths)
	case d.owner.preferred:
		data := make([]byte, 4)
		effect := EffectCopy
		if d.offer.Move {
			effect = EffectMove
		}
		binary.LittleEndian.PutUint32(data, uint32(effect))
		h = clipboardBytesGlobal(data)
	case d.owner.token:
		h = clipboardBytesGlobal(append([]byte(d.offer.Token), 0))
	}
	if h == 0 {
		return hrOutOfMemory
	}
	// The medium owns a reference to the offer until ReleaseStgMedium. A
	// consumer may release IDataObject before it finishes reading file paths.
	keeper := &clipboardMedium{h: h, source: d}
	keeper.vtbl = &clipboardMediumVtbl[0]
	d.owner.root(&keeper.clipboardCOM, keeper)
	clipboardAddRef(this)
	*medium = stgMedium{tyMed: tymedHglobal, hGlobal: h, pUnk: uintptr(unsafe.Pointer(keeper))}
	return hrOK
}
func clipboardBytesGlobal(data []byte) uintptr {
	if len(data) == 0 {
		return 0
	}
	h := clipboardCall(globalAlloc, gmemMoveable, uintptr(len(data)))
	if h == 0 {
		return 0
	}
	p := clipboardCall(globalLock, h)
	if p == 0 {
		clipboardCall(globalFree, h)
		return 0
	}
	copy(unsafe.Slice((*byte)(ptr(p)), len(data)), data)
	clipboardCall(globalUnlock, h)
	return h
}
func clipboardSetData(this, pFmt, pMedium, release uintptr) uintptr {
	if pFmt == 0 || pMedium == 0 {
		return hrPointer
	}
	d := (*clipboardData)(ptr(this))
	f := (*formatEtc)(ptr(pFmt))
	medium := (*stgMedium)(ptr(pMedium))
	if f.target != 0 || f.aspect != dvaspectContent || f.index != -1 || f.tyMed&tymedHglobal == 0 || medium.tyMed != tymedHglobal || medium.hGlobal == 0 {
		return hrFormatEtc
	}
	if f.format != d.owner.performed && f.format != d.owner.logical && f.format != d.owner.succeeded {
		return hrFormatEtc
	}
	if clipboardCall(cbGlobalSize, medium.hGlobal) < 4 {
		return hrInvalidArg
	}
	p := clipboardCall(globalLock, medium.hGlobal)
	if p == 0 {
		return hrInvalidArg
	}
	effect := Effect(*(*uint32)(ptr(p)))
	clipboardCall(globalUnlock, medium.hGlobal)
	if release != 0 {
		clipboardCall(cbReleaseMedium, pMedium)
		*medium = stgMedium{}
	}
	d.callbacks.confirm(effect)
	return hrOK
}
func clipboardEnum(this, direction, out uintptr) uintptr {
	if out == 0 {
		return hrPointer
	}
	*(*uintptr)(ptr(out)) = 0
	if direction != datadirGet {
		return hrNotImpl
	}
	d := (*clipboardData)(ptr(this))
	e := &clipboardFormatEnum{values: d.formats()}
	e.vtbl = &clipboardEnumVtbl[0]
	d.owner.root(&e.clipboardCOM, e)
	*(*uintptr)(ptr(out)) = uintptr(unsafe.Pointer(e))
	return hrOK
}

type clipboardFormatEnum struct {
	clipboardCOM
	values []formatEtc
	pos    int
}

func clipboardEnumNext(this, count, dest, fetched uintptr) uintptr {
	e := (*clipboardFormatEnum)(ptr(this))
	if count > 0 && dest == 0 || count > 1 && fetched == 0 {
		return hrPointer
	}
	n := uintptr(0)
	for n < count && e.pos < len(e.values) {
		*(*formatEtc)(ptr(dest + n*formatEtcSize)) = e.values[e.pos]
		e.pos++
		n++
	}
	if fetched != 0 {
		*(*uint32)(ptr(fetched)) = uint32(n)
	}
	if n != count {
		return hrFalse
	}
	return hrOK
}
func clipboardEnumClone(this, out uintptr) uintptr {
	if out == 0 {
		return hrPointer
	}
	*(*uintptr)(ptr(out)) = 0
	e := (*clipboardFormatEnum)(ptr(this))
	clone := &clipboardFormatEnum{values: append([]formatEtc(nil), e.values...), pos: e.pos}
	clone.vtbl = e.vtbl
	e.owner.root(&clone.clipboardCOM, clone)
	*(*uintptr)(ptr(out)) = uintptr(unsafe.Pointer(clone))
	return hrOK
}

var (
	clipboardDataVtbl = []uintptr{
		syscall.NewCallback(func(this, a, b uintptr) uintptr { return clipboardQI(this, a, b, iidIDataObject) }), syscall.NewCallback(clipboardAddRef), syscall.NewCallback(clipboardRelease),
		syscall.NewCallback(clipboardGetData), syscall.NewCallback(func(_, _, _ uintptr) uintptr { return hrNotImpl }), syscall.NewCallback(clipboardQueryData), syscall.NewCallback(func(_, _, _ uintptr) uintptr { return hrNotImpl }), syscall.NewCallback(clipboardSetData), syscall.NewCallback(clipboardEnum), syscall.NewCallback(adviseUnsupported), syscall.NewCallback(func(_, _, _ uintptr) uintptr { return hrNotImpl }), syscall.NewCallback(func(_, _, _ uintptr) uintptr { return hrNotImpl }),
	}
	clipboardEnumVtbl = []uintptr{
		syscall.NewCallback(func(this, a, b uintptr) uintptr { return clipboardQI(this, a, b, iidIEnumFORMATETC) }), syscall.NewCallback(clipboardAddRef), syscall.NewCallback(clipboardRelease), syscall.NewCallback(clipboardEnumNext),
		syscall.NewCallback(func(this, count uintptr) uintptr {
			e := (*clipboardFormatEnum)(ptr(this))
			remaining := len(e.values) - e.pos
			if count > uintptr(remaining) {
				e.pos = len(e.values)
				return hrFalse
			}
			e.pos += int(count)
			return hrOK
		}),
		syscall.NewCallback(func(this uintptr) uintptr { (*clipboardFormatEnum)(ptr(this)).pos = 0; return hrOK }), syscall.NewCallback(clipboardEnumClone),
	}
)
