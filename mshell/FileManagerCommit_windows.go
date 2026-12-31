package main

import (
	"errors"
	"fmt"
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

// Windows always has the exclusive rename and never a swap of two files, so
// fmPublication sets the old file aside for an overwrite. A driver that says
// "not supported" to the rename is a failure, so errors.Is would be wrong:
// the way with hard links loses the read-only attribute here.
func fmUnsupported(err error) bool { return err == errors.ErrUnsupported }

func fmExchange(_ *os.File, _ string, _ *os.File, _ string) error { return errors.ErrUnsupported }

func fmRename(from *os.File, src string, dir *os.File, dst string) error {
	return fmMoveExclusive(from, src, dir, dst)
}

func fmLinkExclusive(_ *os.File, src string, _ *os.File, dst string) (bool, error) {
	return true, os.Link(src, dst) // only in tests
}

func fmUnlink(_ *os.File, path string) error { return os.Remove(path) }

func fmLookAt(_ *os.File, path string) (os.FileInfo, error) { return fmLstat(path) }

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

// A directory cannot be moved while we hold an entry in it open.
func fmDirectoryPath(*os.File) string { return "" }

// fmEntryID tells an entry from any other that gets its name later, also if
// nobody holds it open. NTFS does not use an index again. Other file systems
// can, so it has the time when the entry was made too.
func fmEntryID(f *os.File) (string, error) {
	var s windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &s); err != nil {
		return "", &os.PathError{Op: "stat", Path: f.Name(), Err: err}
	}
	return fmt.Sprintf("%x.%x.%x.%x.%x", s.VolumeSerialNumber, s.FileIndexHigh, s.FileIndexLow,
		s.CreationTime.HighDateTime, s.CreationTime.LowDateTime), nil
}
