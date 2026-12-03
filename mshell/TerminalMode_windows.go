//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// Windows console modes have no termios equivalent; the library's raw mode
// disables line input, echo, and processed input, which is what the editor
// needs. The saved cooked state is still restored by leaveRawMode.
func setRawTerminalMode(fd int) error {
	_, err := term.MakeRaw(fd)
	return err
}

// turnOffTerminalEcho stops the console from showing typed keys itself,
// and changes nothing else. leaveRawMode and enterRawMode both set echo
// again, so nothing has to turn it back on.
func turnOffTerminalEcho(fd int) error {
	var mode uint32
	if err := windows.GetConsoleMode(windows.Handle(fd), &mode); err != nil {
		return err
	}
	return windows.SetConsoleMode(windows.Handle(fd), mode&^windows.ENABLE_ECHO_INPUT)
}
