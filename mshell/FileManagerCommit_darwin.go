package main

import (
	"fmt"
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

// macOS can tell too, but only with a call that x/sys does not have.
func fmDirectoryPath(*os.File) string { return "" }

// fmEntryID tells an entry from any other that gets its name later, also if
// nobody holds it open and its inode is used again. So it has the time when
// the entry was made. A program can set that, which makes it another one.
func fmEntryID(f *os.File) (string, error) {
	var s unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &s); err != nil {
		return "", &os.PathError{Op: "stat", Path: f.Name(), Err: err}
	}
	return fmt.Sprintf("%x.%x.%x.%x", uint32(s.Dev), s.Ino, uint64(s.Btim.Sec), uint64(s.Btim.Nsec)), nil
}
