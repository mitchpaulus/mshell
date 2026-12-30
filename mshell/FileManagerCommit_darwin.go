package main

import "golang.org/x/sys/unix"

const fmDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY
const fmEntryFlags = unix.O_EVTONLY | unix.O_SYMLINK

func renameExclusive(fromDir int, from string, toDir int, to string) error {
	return unix.RenameatxNp(fromDir, from, toDir, to, unix.RENAME_EXCL)
}
