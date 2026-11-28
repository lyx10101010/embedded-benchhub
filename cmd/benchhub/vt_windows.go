package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableVT makes the Windows console understand the escape sequences a
// device prints (colours, cursor movement). Windows Terminal does already;
// the classic console window needs to be told.
func enableVT() {
	h := windows.Handle(os.Stdout.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) == nil {
		_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
}
