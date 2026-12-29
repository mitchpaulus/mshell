//go:build darwin || windows

package main

import "os"

func fmOutputFile(tty *os.File) (*os.File, func(), func()) {
	return tty, func() {}, func() {}
}
