package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const fmDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY
const fmEntryFlags = unix.O_EVTONLY | unix.O_SYMLINK

func fmMoveExclusive(from *os.File, src string, dir *os.File, dst string) error {
	return unix.RenameatxNp(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst), unix.RENAME_EXCL)
}

func fmExchange(from *os.File, src string, dir *os.File, dst string) error {
	return unix.RenameatxNp(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst), unix.RENAME_SWAP)
}
