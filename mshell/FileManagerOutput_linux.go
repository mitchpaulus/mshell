package main

import (
	"os"
	"strconv"
	"syscall"
	"time"
)

// A separate open file description lets Go interrupt a full PTY without
// changing O_NONBLOCK or the write deadline on the shell's own descriptor.
func fmOutputFile(tty *os.File) (*os.File, func(), func()) {
	out, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(int(tty.Fd())),
		os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return tty, func() {}, func() {}
	}
	return out, func() { out.Close() }, func() { out.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)) }
}
