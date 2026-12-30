package main

import "golang.org/x/sys/unix"

const fmDirectoryFlags = unix.O_PATH | unix.O_DIRECTORY
const fmEntryFlags = unix.O_PATH | unix.O_NOFOLLOW

func renameExclusive(fromDir int, from string, toDir int, to string) error {
	return unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_NOREPLACE)
}
