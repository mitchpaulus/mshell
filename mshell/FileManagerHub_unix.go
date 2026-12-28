//go:build linux || darwin

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// Use a fixed short parent even if TMPDIR is long. ensureHistoryDir checks
// ownership, refuses symlinks and removes group and other permissions.
func shortHubDir() (string, error) {
	dir := "/tmp/msh-fm-" + strconv.Itoa(os.Geteuid())
	return dir, ensureHistoryDir(dir)
}

// lockFile takes the lock that is the file at path, and waits for it if it
// is taken. The system releases it when the process ends.
func lockFile(path string) (unlock func(), err error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX)
		if err == nil {
			return func() { file.Close() }, nil
		}
		if err != unix.EINTR {
			file.Close()
			return nil, &os.PathError{Op: "lock", Path: path, Err: err}
		}
	}
}

// hubExecutable is the program to start as the hub: this one, also after its
// file was replaced by a newer version.
func hubExecutable() (string, error) {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/proc/self/exe"); err == nil {
			return "/proc/self/exe", nil
		}
	}
	return os.Executable()
}

// startDetached starts a process that outlives this one and its terminal.
func startDetached(command func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := command()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

func renameMayWork(err error) bool { return false }
