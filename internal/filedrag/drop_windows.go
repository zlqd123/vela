//go:build windows

package filedrag

import (
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")

	getActiveWindow          = user32.NewProc("GetActiveWindow")
	getWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	getDpiForWindow          = user32.NewProc("GetDpiForWindow")
	screenToClient           = user32.NewProc("ScreenToClient")
	getAsyncKeyState         = user32.NewProc("GetAsyncKeyState")
	setWindowLongPtrW        = user32.NewProc("SetWindowLongPtrW")
	setWindowLongW           = user32.NewProc("SetWindowLongW")
	callWindowProcW          = user32.NewProc("CallWindowProcW")
	defWindowProcW           = user32.NewProc("DefWindowProcW")
	getCurrentThreadId       = kernel32.NewProc("GetCurrentThreadId")
	globalAlloc              = kernel32.NewProc("GlobalAlloc")
	globalLock               = kernel32.NewProc("GlobalLock")
	globalUnlock             = kernel32.NewProc("GlobalUnlock")
	globalFree               = kernel32.NewProc("GlobalFree")
	dragAcceptFiles          = shell32.NewProc("DragAcceptFiles")
	dragQueryFileW           = shell32.NewProc("DragQueryFileW")
	dragQueryPoint           = shell32.NewProc("DragQueryPoint")
	dragFinish               = shell32.NewProc("DragFinish")
	oleInitialize            = ole32.NewProc("OleInitialize")
	oleUninitialize          = ole32.NewProc("OleUninitialize")
	doDragDrop               = ole32.NewProc("DoDragDrop")
)

// Win32 constants.
const (
	wmDropFiles  = 0x0233
	wmNcDestroy  = 0x0082
	gwlpWndProc  = -4 // int: where a window keeps its window procedure
	gmemMoveable = 0x0002
	vkLButton    = 0x01
)

// point is Win32 POINT.
type point struct{ x, y int32 }

// call invokes a Win32 procedure and returns its result register.
func call(p *syscall.LazyProc, args ...uintptr) uintptr {
	r, _, _ := p.Call(args...)
	return r
}

// lo32 reads the 32-bit value a Win32 call left in its result register.
func lo32(v uintptr) uint32 { return uint32(v) }

// ptr turns an address the system handed back into a Go pointer. The
// round trip through its own address is what keeps go vet's unsafeptr
// check satisfied; what it points at has to be alive.
func ptr(v uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&v)) }

// nIndex passes a signed Win32 index where the callee reads an int: the
// low 32 bits carry the value, in two's complement.
func nIndex(v int) uintptr { return uintptr(uint32(v)) }

// ButtonHeld reports whether the left mouse button is physically down.
func ButtonHeld() bool {
	return call(getAsyncKeyState, vkLButton)&0x8000 != 0
}

// dropSink is a window that takes files dropped from other programs.
type dropSink struct {
	prev   uintptr // the window procedure that was there before
	onDrop func(paths []string, x, y float32)
}

var (
	sinkMu sync.Mutex
	sinks  = map[uintptr]*dropSink{} // window → sink
)

var dropWndProc = syscall.NewCallback(wndProc)

// wndProc sits ahead of the GUI toolkit's own window procedure. It
// answers WM_DROPFILES and passes everything else on.
func wndProc(hwnd, msg, wparam, lparam uintptr) (result uintptr) {
	defer func() {
		if recover() != nil {
			result = call(defWindowProcW, hwnd, msg, wparam, lparam)
		}
	}()
	sinkMu.Lock()
	sink := sinks[hwnd]
	sinkMu.Unlock()
	switch msg {
	case wmDropFiles:
		if sink != nil {
			paths, x, y := dropPaths(hwnd, wparam)
			if len(paths) > 0 {
				sink.onDrop(paths, x, y)
			}
			return 0
		}
	case wmNcDestroy:
		sinkMu.Lock()
		delete(sinks, hwnd)
		sinkMu.Unlock()
	}
	if sink == nil || sink.prev == 0 {
		return call(defWindowProcW, hwnd, msg, wparam, lparam)
	}
	return call(callWindowProcW, sink.prev, hwnd, msg, wparam, lparam)
}

// dropPaths reads the dropped paths and the drop point (in window
// points) out of a WM_DROPFILES handle, then releases it.
func dropPaths(hwnd, hDrop uintptr) (paths []string, x, y float32) {
	const failed = 0xFFFFFFFF // what DragQueryFileW answers when it fails
	var pt point
	client := call(dragQueryPoint, hDrop, uintptr(unsafe.Pointer(&pt)))
	if count := uint32(call(dragQueryFileW, hDrop, failed, 0, 0)); count != failed {
		paths = make([]string, 0, count)
		for i := uint32(0); i < count; i++ {
			n := uint32(call(dragQueryFileW, hDrop, uintptr(i), 0, 0))
			if n == 0 || n == failed {
				continue
			}
			buf := make([]uint16, n+1)
			call(dragQueryFileW, hDrop, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			paths = append(paths, syscall.UTF16ToString(buf))
		}
	}
	call(dragFinish, hDrop)
	// DragQueryPoint returns client pixels when the pointer is inside the
	// client area, and screen pixels otherwise. Synthetic go-gui events are
	// addressed to the client layout, so normalize both cases first.
	if client == 0 && call(screenToClient, hwnd, uintptr(unsafe.Pointer(&pt))) == 0 {
		pt.x, pt.y = -1, -1
	}
	// Windows reports physical pixels; go-gui lays out in logical points.
	scale := float32(1)
	if dpi := uint32(call(getDpiForWindow, hwnd)); dpi > 0 {
		scale = float32(dpi) / 96
	}
	return paths, float32(pt.x) / scale, float32(pt.y) / scale
}

// setWindowProc installs proc as a window's window procedure and returns
// the one it replaces, or 0. 32-bit Windows has no SetWindowLongPtrW.
func setWindowProc(hwnd, proc uintptr) uintptr {
	set := setWindowLongW
	if setWindowLongPtrW.Find() == nil {
		set = setWindowLongPtrW
	}
	return call(set, hwnd, nIndex(gwlpWndProc), proc)
}

// Supported reports whether this platform can perform system file drags.
func Supported() bool { return true }

// Accept makes the calling thread's active window take files dragged
// onto it from other programs. Each drop calls onDrop on that thread,
// inside the window's message handling, with the dropped paths and the
// pointer in window points. It reports whether there was such a window.
func Accept(onDrop func(paths []string, x, y float32)) bool {
	hwnd := call(getActiveWindow)
	thread := call(getCurrentThreadId)
	owner := call(getWindowThreadProcessId, hwnd, 0)
	if hwnd == 0 || owner != thread {
		return false
	}
	sinkMu.Lock()
	if sinks[hwnd] != nil {
		sinkMu.Unlock()
		return true
	}
	sinks[hwnd] = &dropSink{onDrop: onDrop}
	sinkMu.Unlock()
	prev := setWindowProc(hwnd, dropWndProc)
	if prev == 0 {
		sinkMu.Lock()
		delete(sinks, hwnd)
		sinkMu.Unlock()
		return false
	}
	sinkMu.Lock()
	sinks[hwnd].prev = prev
	sinkMu.Unlock()
	call(dragAcceptFiles, hwnd, 1)
	return true
}
