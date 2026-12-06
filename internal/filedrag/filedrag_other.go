//go:build !windows

package filedrag

// Accept does nothing: this system has no file drop wired up.
func Accept(func([]string, float32, float32)) bool { return false }

// Supported reports whether this platform can perform system file drags.
func Supported() bool { return false }

// ButtonHeld always reports a released button.
func ButtonHeld() bool { return false }

// DragOut cannot drag: this system has no file drag.
func DragOut([]string) (Effect, error) { return EffectNone, ErrUnsupported }
