//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
)

// Pin both ends of every move, including capture and recovery.
func fmMoveExclusive(fromDir *os.File, from string, toDir *os.File, to string) error {
	return renameExclusive(int(fromDir.Fd()), filepath.Base(from), int(toDir.Fd()), filepath.Base(to))
}

// Unix stat results already include the device and inode at lookup time.
func fmStat(path string) (os.FileInfo, error)  { return os.Stat(path) }
func fmLstat(path string) (os.FileInfo, error) { return os.Lstat(path) }

func fmOpenEntry(path string) (*os.File, error) {
	return os.OpenFile(path, fmEntryFlags, 0)
}
