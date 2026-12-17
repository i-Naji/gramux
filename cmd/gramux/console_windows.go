package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// colours lets an older console understand the codes that draw the QR code.
func colours() {
	h := windows.Handle(os.Stdout.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) == nil {
		_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
}
