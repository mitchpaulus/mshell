//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Use the user's temporary directory and its short name when available.
func shortHubDir() (string, error) {
	dir := filepath.Join(os.TempDir(), "msh-fm")
	if err := ensureHistoryDir(dir); err != nil {
		return "", err
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	var buf [windows.MAX_PATH]uint16
	if n, err := windows.GetShortPathName(path, &buf[0], uint32(len(buf))); err == nil && n < uint32(len(buf)) {
		dir = windows.UTF16ToString(buf[:n])
	}
	return dir, nil
}

// lockFileContext takes the lock that is the file at path, and waits for it if it
// is taken. The system releases it when the process ends.
func lockFileContext(ctx context.Context, path string) (unlock func(), err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(file.Fd())
	for {
		err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
		if err == nil {
			break
		}
		if err != windows.ERROR_LOCK_VIOLATION {
			file.Close()
			return nil, &os.PathError{Op: "lock", Path: path, Err: err}
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return func() {
		// Closing also unlocks it, but not always at once.
		windows.UnlockFileEx(handle, 0, 1, 0, new(windows.Overlapped))
		file.Close()
	}, nil
}

func hubExecutable() (string, error) { return os.Executable() }

// startDetached starts a process that outlives this one and its console.
func startDetached(command func() *exec.Cmd) (*exec.Cmd, error) {
	const detached = windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP
	// A job can end its processes together. Not every job lets one leave.
	cmd := command()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detached | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); err == nil {
		return cmd, nil
	}
	cmd = command()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detached}
	return cmd, cmd.Start()
}

func renameMayWork(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
