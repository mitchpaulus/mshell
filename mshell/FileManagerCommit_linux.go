package main

import "golang.org/x/sys/unix"

const fmDirectoryFlags = unix.O_PATH | unix.O_DIRECTORY

func renameExclusive(from string, at int, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, at, to, unix.RENAME_NOREPLACE)
}
