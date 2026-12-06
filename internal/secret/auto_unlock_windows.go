//go:build windows

package secret

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func AutoUnlockSupported() bool { return true }

func protectAutoUnlock(plain []byte) ([]byte, error)    { return dpapiAutoUnlock(plain, true) }
func unprotectAutoUnlock(sealed []byte) ([]byte, error) { return dpapiAutoUnlock(sealed, false) }

func dpapiAutoUnlock(input []byte, protect bool) ([]byte, error) {
	if len(input) == 0 {
		return nil, ErrAutoUnlockStale
	}
	in := windows.DataBlob{Size: uint32(len(input)), Data: &input[0]}
	var out windows.DataBlob
	// UI forbidden and no LOCAL_MACHINE flag: only this Windows account can
	// recover the credential. The output is always Windows-owned LocalAlloc.
	const uiForbidden = 0x1
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, uiForbidden, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, uiForbidden, &out)
	}
	runtime.KeepAlive(input)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data)))) }()
	data := unsafe.Slice(out.Data, int(out.Size))
	result := append([]byte(nil), data...)
	clear(data)
	return result, nil
}
