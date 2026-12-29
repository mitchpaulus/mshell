//go:build linux || darwin

package main

import (
	"io"
	"os"
	"os/signal"

	"golang.org/x/sys/unix"
)

// Wait for readiness, not bytes. A job may finish and hand the terminal to
// a child while the poll is outstanding. Closing the pipe wakes it on exit.
func watchTerminal(fd int, resized chan os.Signal) (*terminalReader, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	signal.Notify(resized, unix.SIGWINCH)
	wake := int32(r.Fd())
	wait := func() bool {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: wake, Events: unix.POLLIN}}
		for {
			_, err := unix.Poll(fds, -1)
			if err != unix.EINTR {
				return fds[1].Revents == 0
			}
		}
	}
	read := func(buf []byte) (int, error) {
		// A foreground program may have consumed the reported input.
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 0)
		if err == unix.EINTR || (err == nil && n == 0) {
			return 0, nil
		}
		if err != nil || fds[0].Revents&unix.POLLIN == 0 {
			return 0, io.EOF
		}
		n, err = unix.Read(fd, buf)
		if err == unix.EINTR || err == unix.EAGAIN {
			return 0, nil
		}
		if n == 0 && err == nil {
			err = io.EOF
		}
		return n, err
	}
	stop := func() {
		signal.Stop(resized)
		w.Close()
	}
	return startTerminalReader(wait, read, stop, func() { r.Close() }), nil
}

func askForResizes(fd int) {}
