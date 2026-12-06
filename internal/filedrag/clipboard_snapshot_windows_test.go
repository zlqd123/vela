//go:build windows

package filedrag

import (
	"fmt"
	"unsafe"
)

// Eagerly cache every retrievable format before replacing the clipboard. The
// wrapper returned by OleGetClipboard for a non-OLE owner reads the current
// clipboard on demand; retaining only that wrapper cannot restore old contents.
// Failure aborts the opt-in test before it modifies the system clipboard.
func clipboardTestSaveOriginal() (uintptr, error) {
	var source uintptr
	if hr := uint32(clipboardCall(cbOleGet, uintptr(unsafe.Pointer(&source)))); hr != hrOK {
		return 0, clipboardHR("save original OleGetClipboard", hr)
	}
	if source == 0 {
		return 0, nil
	}
	defer comRelease(source)
	var cached uintptr
	if hr := uint32(clipboardCall(shell32.NewProc("SHCreateDataObject"), 0, 0, 0, 0, uintptr(unsafe.Pointer(&iidIDataObject)), uintptr(unsafe.Pointer(&cached)))); hr != hrOK {
		return 0, clipboardHR("SHCreateDataObject(original clipboard)", hr)
	}
	failed := true
	defer func() {
		if failed {
			comRelease(cached)
		}
	}()
	var enumeration uintptr
	if hr := uint32(clipboardCOMCall(source, slotEnumFormatEtc, datadirGet, uintptr(unsafe.Pointer(&enumeration)))); hr != hrOK {
		return 0, clipboardHR("enumerate original clipboard", hr)
	}
	defer comRelease(enumeration)
	for count := 0; count < 512; count++ {
		var f formatEtc
		var fetched uint32
		hr := uint32(clipboardCOMCall(enumeration, 3, 1, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&fetched))))
		if fetched == 0 {
			if hr != hrOK && hr != hrFalse {
				return 0, clipboardHR("enumerate original format", hr)
			}
			failed = false
			return cached, nil
		}
		if f.target != 0 {
			clipboardCall(ole32.NewProc("CoTaskMemFree"), f.target)
			return 0, fmt.Errorf("clipboard original has a target-device format; refusing destructive test")
		}
		var medium stgMedium
		if hr := uint32(clipboardCOMCall(source, slotGetData, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&medium)))); hr != hrOK {
			return 0, clipboardHR("materialize original clipboard", hr)
		}
		hr = uint32(clipboardCOMCall(cached, slotSetData, uintptr(unsafe.Pointer(&f)), uintptr(unsafe.Pointer(&medium)), 1))
		if hr != hrOK {
			clipboardCall(cbReleaseMedium, uintptr(unsafe.Pointer(&medium)))
			return 0, clipboardHR("cache original clipboard", hr)
		}
	}
	return 0, fmt.Errorf("clipboard original has too many formats; refusing destructive test")
}
