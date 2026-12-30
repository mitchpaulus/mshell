package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const fmDirectoryFlags = unix.O_PATH | unix.O_DIRECTORY
const fmEntryFlags = unix.O_PATH | unix.O_NOFOLLOW

func fmMoveExclusive(from *os.File, src string, dir *os.File, dst string) error {
	return unix.Renameat2(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst), unix.RENAME_NOREPLACE)
}

func fmExchange(from *os.File, src string, dir *os.File, dst string) error {
	return unix.Renameat2(int(from.Fd()), filepath.Base(src), int(dir.Fd()), filepath.Base(dst), unix.RENAME_EXCHANGE)
}
