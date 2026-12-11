//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// ENABLE_VIRTUAL_TERMINAL_PROCESSING is not exported by every x/sys version.
const enableVirtualTerminalProcessing = 0x0004

// enableANSI switches the Windows console into VT100 mode so ANSI colors work.
// It reports whether colors may be used.
func enableANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return false
	}
	if mode&enableVirtualTerminalProcessing != 0 {
		return true
	}
	return windows.SetConsoleMode(h, mode|enableVirtualTerminalProcessing) == nil
}
