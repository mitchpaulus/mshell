//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Use a descriptor for the destination. Even if its name is reused after
// validation, renameat cannot redirect a cut into the new directory.
func (d fmDestination) publish(dir *os.File, from string, replace bool) error {
	at, name := int(dir.Fd()), filepath.Base(d.path)
	if replace {
		return unix.Renameat(unix.AT_FDCWD, from, at, name)
	}
	return renameExclusive(from, at, name)
}

// Unix stat results already include the device and inode at lookup time.
func fmStat(path string) (os.FileInfo, error)  { return os.Stat(path) }
func fmLstat(path string) (os.FileInfo, error) { return os.Lstat(path) }
