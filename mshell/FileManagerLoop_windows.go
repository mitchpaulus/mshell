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

func watchTerminal(fd int, resized chan os.Signal) (*terminalReader, error) {
	handle := windows.Handle(fd)
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	nulKey, _, _ := procVkKeyScanW.Call(0)
	decoder := &consoleDecoder{nulKey: uint16(nulKey & 0xFF)}
	records := make([]consoleInputRecord, 1024)
	wait := func() bool {
		if len(decoder.out) > 0 {
			return true
		}
		event, err := windows.WaitForMultipleObjects([]windows.Handle{stop, handle}, false, windows.INFINITE)
		return err != nil || event != windows.WAIT_OBJECT_0
	}
	read := func(buf []byte) (int, error) {
		var queued uint32
		if ok, _, err := procGetNumberOfConsoleInputEvents.Call(uintptr(handle), uintptr(unsafe.Pointer(&queued))); ok == 0 {
			return 0, err
		}
		if n := decoder.take(buf, queued > 0); n != 0 || queued == 0 {
			return n, nil
		}
		var count uint32
		ok, _, err := procReadConsoleInputW.Call(uintptr(handle), uintptr(unsafe.Pointer(&records[0])),
			uintptr(min(queued, uint32(len(records)))), uintptr(unsafe.Pointer(&count)))
		if ok == 0 {
			return 0, err
		}
		if decoder.add(records[:count]) {
			select {
			case resized <- consoleResize{}:
			default:
			}
		}
		return decoder.take(buf, count < queued), nil
	}
	return startTerminalReader(wait, read, func() { windows.SetEvent(stop) }, func() { windows.CloseHandle(stop) }), nil
}

// askForResizes makes the console give a record when the window changes
// size. Restoring the console's mode ends it.
func askForResizes(fd int) {
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(fd), &mode) == nil {
		windows.SetConsoleMode(windows.Handle(fd), mode|windows.ENABLE_WINDOW_INPUT)
	}
}
