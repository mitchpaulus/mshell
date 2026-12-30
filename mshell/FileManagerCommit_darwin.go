package main

import "golang.org/x/sys/unix"

const fmDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY

func renameExclusive(from string, at int, to string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, from, at, to, unix.RENAME_EXCL)
}
