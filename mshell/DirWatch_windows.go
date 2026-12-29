package main

import (
	"context"
	"errors"
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

// dirWatcher watches directories, each with a change notification and a
// goroutine that waits for it.
type dirWatcher struct {
	ctx context.Context
	cancel context.CancelFunc
}

const changeFilter = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
	windows.FILE_NOTIFY_CHANGE_ATTRIBUTES | windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE

func newDirWatcher() (*dirWatcher, error) {
	ctx, cancel := context.WithCancel(context.Background())
	return &dirWatcher{ctx, cancel}, nil
}

// Include watches whose directory or preview read has not yet returned.
func (w *dirWatcher) close() {
	if w != nil {
		w.cancel()
	}
}

func (w *dirWatcher) watch(dir string, changed chan<- struct{}) (*dirWatch, error) {
	if w == nil {
		return nil, errors.ErrUnsupported
	}
	stopped, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, os.NewSyscallError("CreateEvent", err)
	}
	notification, err := windows.FindFirstChangeNotification(dir, false, changeFilter)
	if err != nil {
		windows.CloseHandle(stopped)
		return nil, &os.PathError{Op: "watch", Path: dir, Err: err}
	}
	released := make(chan struct{})
	d := &dirWatch{dir: dir, changed: changed, released: released}
	stop := sync.OnceFunc(func() {
		windows.SetEvent(stopped)
		go func() {
			<-released
			windows.CloseHandle(stopped)
		}()
	})
	forget := context.AfterFunc(w.ctx, stop)
	d.stopWatch = func() {
		forget()
		stop()
	}
	go func() {
		ended := waitForChanges(d, notification, stopped)
		// An open handle keeps a removed directory from going away, so the
		// report comes after this.
		windows.FindCloseChangeNotification(notification)
		close(released)
		if ended {
			d.ended.Store(true)
			d.report()
		}
	}()
	return d, nil
}

// waitForChanges reports changes until the watch is stopped, or until it
// fails, such as when the directory is removed. It says whether it failed.
func waitForChanges(d *dirWatch, notification, stopped windows.Handle) bool {
	for {
		event, err := windows.WaitForMultipleObjects([]windows.Handle{stopped, notification}, false, windows.INFINITE)
		if err != nil {
			return true
		}
		if event == windows.WAIT_OBJECT_0 {
			return false
		}
		if windows.FindNextChangeNotification(notification) != nil {
			return true
		}
		d.report()
		if event, _ := windows.WaitForSingleObject(stopped, uint32(watchPause.Milliseconds())); event == windows.WAIT_OBJECT_0 {
			return false
		}
	}
}
