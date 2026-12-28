//go:build windows

package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procVkKeyScanW = windows.NewLazySystemDLL("user32.dll").NewProc("VkKeyScanW")

// consoleResize is the report that the console changed size.
type consoleResize struct{}

func (consoleResize) String() string { return "console resize" }
func (consoleResize) Signal()        {}

// watchTerminal returns the function that reads the terminal. While it
// reads, it reports to resized when the window changes size. The function to
// stop the reports has nothing to do.
func watchTerminal(fd int, resized chan os.Signal) (read func([]byte) (int, error), stop func()) {
	handle := windows.Handle(fd)
	nulKey, _, _ := procVkKeyScanW.Call(0)
	decoder := &consoleDecoder{nulKey: uint16(nulKey & 0xFF)}
	records := make([]consoleInputRecord, 1024)
	read = func(buf []byte) (int, error) {
		for more := len(decoder.out) > 0; ; {
			if n := decoder.take(buf, more); n > 0 {
				return n, nil
			}
			var count uint32
			// This waits until there is a record.
			ok, _, err := procReadConsoleInputW.Call(uintptr(handle), uintptr(unsafe.Pointer(&records[0])),
				uintptr(len(records)), uintptr(unsafe.Pointer(&count)))
			if ok == 0 {
				return 0, err
			}
			if decoder.add(records[:count]) {
				select {
				case resized <- consoleResize{}:
				default: // one is waiting already
				}
			}
			more = int(count) == len(records)
		}
	}
	return read, func() {}
}

// askForResizes makes the console give a record when the window changes
// size. Restoring the console's mode ends it.
func askForResizes(fd int) {
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(fd), &mode) == nil {
		windows.SetConsoleMode(windows.Handle(fd), mode|windows.ENABLE_WINDOW_INPUT)
	}
}
