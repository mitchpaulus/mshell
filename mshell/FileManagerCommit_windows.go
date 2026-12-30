package main

import (
	"os"

	"golang.org/x/sys/windows"
)

const fmDirectoryFlags = os.O_RDONLY

func fmMoveExclusive(_ *os.File, from string, _ *os.File, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, 0)
}

// os.Stat and os.Lstat may defer the Windows file ID lookup until the
// first os.SameFile comparison. A prompt can outlive the original entry.
// Stat a handle now to capture the volume and file index before waiting.
func fmStat(path string) (os.FileInfo, error) {
	return fmIdentity(path, windows.FILE_FLAG_BACKUP_SEMANTICS)
}

func fmLstat(path string) (os.FileInfo, error) {
	return fmIdentity(path, windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT)
}

func fmIdentity(path string, flags uint32) (os.FileInfo, error) {
	f, err := fmOpenIdentity(path, flags)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

func fmOpenEntry(path string) (*os.File, error) {
	return fmOpenIdentity(path, windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT)
}

func fmOpenIdentity(path string, flags uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, 0, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
