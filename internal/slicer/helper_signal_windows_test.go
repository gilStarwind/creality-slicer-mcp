//go:build windows

package slicer

// helperRaiseSignal does nothing: Windows has no signals.
func helperRaiseSignal(string) {}
