//go:build !windows

package main

import "os"

// enableANSI reports whether ANSI colors may be used. On non-Windows consoles
// (terminals) escape sequences are supported natively.
func enableANSI(*os.File) bool { return true }
