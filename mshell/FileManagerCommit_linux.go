package main

import (
	"fmt"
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

// fmDirectoryPath gives the path that an open directory has now, or "".
func fmDirectoryPath(dir *os.File) string {
	path, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
	return path
}

// fmEntryID tells an entry from any other that gets its name later, also if
// nobody holds it open and its inode is used again. So it has the time when
// the entry was made. Where the file system does not keep that, it has the
// time of the last change: a changed entry then counts as another one.
func fmEntryID(f *os.File) (string, error) {
	fd := int(f.Fd())
	var s unix.Statx_t
	if unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_INO|unix.STATX_BTIME, &s) == nil && s.Mask&unix.STATX_BTIME != 0 {
		return fmt.Sprintf("%x.%x.%x.%x.%x", s.Dev_major, s.Dev_minor, s.Ino, uint64(s.Btime.Sec), s.Btime.Nsec), nil
	}
	var old unix.Stat_t
	if err := unix.Fstat(fd, &old); err != nil {
		return "", &os.PathError{Op: "stat", Path: f.Name(), Err: err}
	}
	return fmt.Sprintf("c.%x.%x.%x.%x", old.Dev, old.Ino, uint64(old.Ctim.Sec), uint64(old.Ctim.Nsec)), nil
}
