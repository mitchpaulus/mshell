package main

import (
	"os"

	"golang.org/x/sys/windows"
)

const fmDirectoryFlags = os.O_RDONLY

func (d fmDestination) publish(_ *os.File, from string, replace bool) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(d.path)
	if err != nil {
		return err
	}
	var flags uint32
	if replace {
		flags = windows.MOVEFILE_REPLACE_EXISTING
	}
	return windows.MoveFileEx(src, dst, flags)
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
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, 0, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return f.Stat()
}
