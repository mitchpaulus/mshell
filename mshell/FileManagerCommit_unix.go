//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Pin both ends of a backup or restore. Only an incoming source is
// resolved by path. No step may overwrite a concurrent creator.
func fmMoveExclusive(fromDir *os.File, from string, toDir *os.File, to string) error {
	at := unix.AT_FDCWD
	if fromDir != nil {
		at, from = int(fromDir.Fd()), filepath.Base(from)
	}
	return renameExclusive(at, from, int(toDir.Fd()), filepath.Base(to))
}

// Unix stat results already include the device and inode at lookup time.
func fmStat(path string) (os.FileInfo, error)  { return os.Stat(path) }
func fmLstat(path string) (os.FileInfo, error) { return os.Lstat(path) }

func fmOpenEntry(path string) (*os.File, error) {
	return os.OpenFile(path, fmEntryFlags, 0)
}
