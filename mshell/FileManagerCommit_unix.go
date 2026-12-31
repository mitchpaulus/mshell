//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The calls of fmPublication. They are relative to directories held open,
// so they stay in those if one is renamed meanwhile.

// fmUnsupported tells whether the file system cannot do such a rename. A
// move of a directory into itself is EINVAL too, and fails again without.
func fmUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, unix.EINVAL)
}

// fmRename replaces what is at dst.
func fmRename(from *os.File, src string, dir *os.File, dst string) error {
	return unix.Renameat(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst))
}

// fmLinkExclusive is fmMoveExclusive for file systems without that. A
// directory cannot have two names, but a rename of one only ever replaces
// an empty directory. The slash makes it fail for anything else at src.
// linked is false if there certainly is no second name.
func fmLinkExclusive(from *os.File, src string, dir *os.File, dst string) (linked bool, err error) {
	info, err := fmLookAt(from, src)
	if err != nil {
		return false, err
	}
	if info.IsDir() {
		return false, unix.Renameat(int(from.Fd()), filepath.Base(src)+"/", int(dir.Fd()), filepath.Base(dst))
	}
	err = unix.Linkat(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst), 0)
	if fmUnsupported(err) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EMLINK) {
		return false, fmt.Errorf("this file system cannot do that without a risk of replacing another file: %w", err)
	}
	return true, err
}

func fmUnlink(dir *os.File, path string) error {
	return unix.Unlinkat(int(dir.Fd()), filepath.Base(path), 0)
}

func fmLookAt(dir *os.File, path string) (os.FileInfo, error) {
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(path), fmEntryFlags|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	return f.Stat()
}

// Unix stat results already include the device and inode at lookup time.
func fmStat(path string) (os.FileInfo, error)  { return os.Stat(path) }
func fmLstat(path string) (os.FileInfo, error) { return os.Lstat(path) }

func fmOpenEntry(path string) (*os.File, error) {
	return os.OpenFile(path, fmEntryFlags, 0)
}
