//go:build !windows

package secret

func AutoUnlockSupported() bool                  { return false }
func protectAutoUnlock([]byte) ([]byte, error)   { return nil, ErrAutoUnlockUnavailable }
func unprotectAutoUnlock([]byte) ([]byte, error) { return nil, ErrAutoUnlockUnavailable }
