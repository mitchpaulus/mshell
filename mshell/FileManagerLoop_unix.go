//go:build linux || darwin

package main

import (
	"os"
	"os/signal"

	"golang.org/x/sys/unix"
)

// watchTerminal starts reporting to resized when the terminal changes size.
// It returns the function that reads the terminal, and one that stops the
// reports.
func watchTerminal(fd int, resized chan os.Signal) (read func([]byte) (int, error), stop func()) {
	signal.Notify(resized, unix.SIGWINCH)
	return os.Stdin.Read, func() { signal.Stop(resized) }
}

// askForResizes does nothing: the system sends SIGWINCH without being asked.
func askForResizes(fd int) {}
